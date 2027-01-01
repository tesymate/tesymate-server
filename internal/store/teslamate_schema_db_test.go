package store

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/migrate"
)

// TestTeslaMateSchema runs the server's read queries against a real TeslaMate schema, loaded
// from testdata/teslamate-schema/<version>.sql. CI runs it for the oldest and newest supported
// TeslaMate releases (.github/workflows/ci.yml, job teslamate-schema). Locally:
//
//	docker run -d --name tm-schema-test -e POSTGRES_PASSWORD=test -p 55433:5432 postgres:17-alpine
//	psql postgres://postgres:test@localhost:55433/postgres -v ON_ERROR_STOP=1 -f testdata/teslamate-schema/4.6.0.sql
//	TESYMATE_TESLAMATE_SCHEMA_DATABASE_URL=postgres://postgres:test@localhost:55433/postgres \
//	  go test ./internal/store/ -run TestTeslaMateSchema
//
// The test adds rows to the TeslaMate tables, so use a disposable database.
func TestTeslaMateSchema(t *testing.T) {
	url := os.Getenv("TESYMATE_TESLAMATE_SCHEMA_DATABASE_URL")
	if url == "" {
		t.Skip("TESYMATE_TESLAMATE_SCHEMA_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s := New(db)

	v, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c := Compatibility(v); c != "supported" {
		t.Fatalf("schema version %d is %s; update MinSchemaVersion / MaxTestedSchemaVers", v, c)
	}
	// Twice: the second run must be a no-op, as on every server restart.
	for range 2 {
		if err := migrate.Up(ctx, db); err != nil {
			t.Fatalf("tesymate migrations: %v", err)
		}
	}
	car := seedTeslaMate(t, db)

	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	r := Range{From: now.AddDate(0, -1, 0), To: now}
	q := AnalyticsQuery{From: &r.From, To: &r.To, Loc: time.UTC, Bucket: "day", WeekStart: time.Monday}
	tz := "UTC"

	check := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, _, err = s.DatabaseInfo(ctx)
	check("DatabaseInfo", err)
	_, err = s.Settings(ctx)
	check("Settings", err)
	cars, err := s.Cars(ctx)
	check("Cars", err)
	if len(cars) != 1 {
		t.Errorf("Cars: got %d, want 1", len(cars))
	}
	_, err = s.Car(ctx, car)
	check("Car", err)
	if _, err = s.LatestState(ctx, car); !errors.Is(err, ErrNotFound) { // no MQTT state saved yet
		check("LatestState", err)
	}
	_, err = s.LiveStates(ctx)
	check("LiveStates", err)
	_, err = s.DataSignals(ctx, car)
	check("DataSignals", err)
	_, err = s.TokensUpdatedAt(ctx)
	check("TokensUpdatedAt", err)
	_, err = s.FillDriveSpeed(ctx, &car)
	check("FillDriveSpeed", err)
	_, err = s.FillDriveRoutes(ctx, &car, r, 10*time.Second)
	check("FillDriveRoutes", err)

	drives, err := s.Drives(ctx, car, r, nil, 50, TagFilter{}, PlaceFilter{})
	check("Drives", err)
	if len(drives.Items) != 1 {
		t.Errorf("Drives: got %d, want 1", len(drives.Items))
	} else {
		id := drives.Items[0].Id
		_, err = s.Drive(ctx, car, id, 500)
		check("Drive", err)
		_, _, err = s.DriveTrack(ctx, car, id)
		check("DriveTrack", err)
	}
	charges, err := s.Charges(ctx, car, r, nil, 50, TagFilter{})
	check("Charges", err)
	if len(charges.Items) != 1 {
		t.Errorf("Charges: got %d, want 1", len(charges.Items))
	} else {
		_, err = s.Charge(ctx, car, charges.Items[0].Id)
		check("Charge", err)
		// The charge behind a charge-end notification, a few minutes after it ended.
		cs, ok, err := s.LatestChargeSession(ctx, car, time.Date(2026, 7, 10, 20, 5, 0, 0, time.UTC))
		check("LatestChargeSession", err)
		if !ok || cs.ID != charges.Items[0].Id || cs.End == nil || cs.UsedKwh == nil || *cs.UsedKwh != 22 || cs.StartLevel == nil || *cs.StartLevel != 60 {
			t.Errorf("LatestChargeSession: %+v %v", cs, ok)
		}
		// Days later the last charge is not the one that just ended.
		if _, ok, err := s.LatestChargeSession(ctx, car, now); err != nil || ok {
			t.Errorf("LatestChargeSession(now): %v %v", ok, err)
		}
	}
	_, err = s.Timeline(ctx, car, r, nil, 50, nil, "", TagFilter{}, PlaceFilter{})
	check("Timeline", err)
	_, err = s.StatsSummary(ctx, car, r)
	check("StatsSummary", err)
	_, err = s.StatsDaily(ctx, car, r, tz, "day")
	check("StatsDaily", err)
	_, err = s.ChargingStats(ctx, car, r, tz)
	check("ChargingStats", err)
	_, err = s.Efficiency(ctx, car, r, tz)
	check("Efficiency", err)
	_, err = s.ParkedDrain(ctx, car, r, tz)
	check("ParkedDrain", err)
	_, err = s.Places(ctx, car, r)
	check("Places", err)
	_, err = s.SpeedStats(ctx, car, r)
	check("SpeedStats", err)
	_, err = s.BatteryHealth(ctx, car)
	check("BatteryHealth", err)
	_, err = s.SoftwareHistory(ctx, car, now)
	check("SoftwareHistory", err)
	_, err = s.TirePressure(ctx, car, r, tz, "day")
	check("TirePressure", err)
	_, err = s.YearReview(ctx, car, 2026, tz)
	check("YearReview", err)
	_, err = s.DriveAnalytics(ctx, car, q, now)
	check("DriveAnalytics", err)
	_, err = s.ChargeAnalytics(ctx, car, q, now)
	check("ChargeAnalytics", err)
	_, err = s.ParkedAnalytics(ctx, car, q, now)
	check("ParkedAnalytics", err)
	_, err = s.DriveMap(ctx, car, r, 100, TagFilter{}, PlaceFilter{})
	check("DriveMap", err)
	_, err = s.ChargeMap(ctx, car, r, 100, "", TagFilter{}, nil)
	check("ChargeMap", err)
	_, err = s.ParkedMap(ctx, car, r, 100, nil)
	check("ParkedMap", err)
	_, err = s.DrivePlaces(ctx, car, r, TagFilter{})
	check("DrivePlaces", err)
	_, err = s.ChargePlaces(ctx, car, r, ChargerAC, TagFilter{})
	check("ChargePlaces", err)
	_, err = s.ParkedPlaces(ctx, car, r)
	check("ParkedPlaces", err)
	_, err = s.Timeline(ctx, car, r, nil, 50, nil, "", TagFilter{},
		PlaceFilter{Start: []string{"Home"}, End: []string{"Work"}, Both: true, At: []string{"Home"}})
	check("Timeline with places", err)
	_, err = s.ExportDrives(ctx, car, r)
	check("ExportDrives", err)
	_, err = s.ExportCharges(ctx, car, r)
	check("ExportCharges", err)
}

// seedTeslaMate inserts one car with a drive, a charge, states and a software update, filling
// only the columns TeslaMate requires in every supported release.
func seedTeslaMate(t *testing.T, db *pgxpool.Pool) int32 {
	t.Helper()
	var car int32
	err := db.QueryRow(context.Background(), `
		WITH cs AS (INSERT INTO public.car_settings DEFAULT VALUES RETURNING id)
		INSERT INTO public.cars (eid, vid, vin, name, model, efficiency, settings_id, inserted_at, updated_at)
		SELECT 1, 1, 'SCHEMATEST', 'Schema test', '3', 0.153, cs.id, now(), now() FROM cs
		RETURNING id`).Scan(&car)
	if err != nil {
		t.Fatalf("seed car: %v", err)
	}
	// Several statements in one Exec use the simple protocol, which takes no parameters.
	_, err = db.Exec(context.Background(), strings.ReplaceAll(`
		INSERT INTO public.geofences (name, latitude, longitude, inserted_at, updated_at)
		VALUES ('Home', 37.44, -122.16, now(), now());
		INSERT INTO public.addresses (display_name, road, city, inserted_at, updated_at)
		VALUES ('Office', 'Main St', 'Mountain View', now(), now());

		INSERT INTO public.positions (car_id, date, latitude, longitude, speed, power, battery_level,
		                              odometer, rated_battery_range_km, outside_temp, elevation,
		                              tpms_pressure_fl, tpms_pressure_fr, tpms_pressure_rl, tpms_pressure_rr)
		SELECT $1, timestamp '2026-07-10 08:00' + g * interval '1 minute', 37.44 + g * 0.001, -122.16,
		       60, 15, 80 - g / 10, 10000 + g, 400 - g, 20, 10, 2.9, 2.9, 2.9, 2.8
		FROM generate_series(0, 30) g;

		INSERT INTO public.drives (car_id, start_date, end_date, duration_min, distance,
		                           start_km, end_km, start_position_id, end_position_id,
		                           start_rated_range_km, end_rated_range_km, start_geofence_id, end_address_id,
		                           speed_max, power_max, power_min, outside_temp_avg)
		SELECT $1, min(date), max(date), 30, 30, 10000, 10030, min(id), max(id), 400, 370, 1, 1, 90, 80, -20, 20
		FROM public.positions;
		UPDATE public.positions SET drive_id = (SELECT max(id) FROM public.drives);

		INSERT INTO public.positions (car_id, date, latitude, longitude, battery_level)
		VALUES ($1, '2026-07-10 18:00', 37.44, -122.16, 60);
		INSERT INTO public.charging_processes (car_id, start_date, end_date, duration_min, position_id,
		                                       geofence_id, start_battery_level, end_battery_level,
		                                       charge_energy_added, charge_energy_used, cost,
		                                       start_rated_range_km, end_rated_range_km, outside_temp_avg)
		VALUES ($1, '2026-07-10 18:00', '2026-07-10 20:00', 120, (SELECT max(id) FROM public.positions),
		        1, 60, 90, 20, 22, 5, 300, 450, 20);
		INSERT INTO public.charges (charging_process_id, date, battery_level, charge_energy_added, charger_power,
		                            charger_voltage, charger_actual_current, charger_phases,
		                            ideal_battery_range_km, rated_battery_range_km, outside_temp)
		SELECT (SELECT max(id) FROM public.charging_processes), timestamp '2026-07-10 18:00' + g * interval '10 minutes',
		       60 + g * 2, g * 1.5, 11, 230, 16, 3, 300 + g * 10, 300 + g * 10, 20
		FROM generate_series(0, 12) g;

		INSERT INTO public.states (car_id, state, start_date, end_date) VALUES
		    ($1, 'online', '2026-07-10 07:00', '2026-07-10 22:00'),
		    ($1, 'asleep', '2026-07-10 22:00', NULL);
		INSERT INTO public.updates (car_id, start_date, end_date, version)
		VALUES ($1, '2026-07-05 02:00', '2026-07-05 02:30', '2026.20.1 abcdef');
	`, "$1", strconv.Itoa(int(car))))
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return car
}
