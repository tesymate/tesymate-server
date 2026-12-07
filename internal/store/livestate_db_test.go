package store

import (
	"context"
	"testing"
	"time"
)

// latestStateSchema adds the TeslaMate columns and tables LatestState reads on top of
// teslaMateSubset.
const latestStateSchema = `
ALTER TABLE public.positions ADD COLUMN car_id smallint, ADD COLUMN usable_battery_level smallint,
    ADD COLUMN rated_battery_range_km numeric, ADD COLUMN est_battery_range_km numeric,
    ADD COLUMN ideal_battery_range_km numeric, ADD COLUMN odometer double precision,
    ADD COLUMN is_climate_on boolean,
    ADD COLUMN tpms_pressure_fl numeric, ADD COLUMN tpms_pressure_fr numeric,
    ADD COLUMN tpms_pressure_rl numeric, ADD COLUMN tpms_pressure_rr numeric;
CREATE TABLE public.states (id serial PRIMARY KEY, car_id smallint, state text, start_date timestamp);
CREATE TABLE public.updates (id serial PRIMARY KEY, car_id smallint, version text, start_date timestamp);
`

func TestLatestStateTirePressureTime(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, latestStateSchema); err != nil {
		t.Fatal(err)
	}
	pos := func(car int, at time.Time, tpms *float64) {
		t.Helper()
		_, err := db.Exec(ctx, `
			INSERT INTO public.positions (car_id, date, latitude, longitude, battery_level, ideal_battery_range_km,
			                              tpms_pressure_fl, tpms_pressure_fr, tpms_pressure_rl, tpms_pressure_rr)
			VALUES ($1, $2, 41, 29, 80, 400, $3, $3, $3, $3)`, car, at, tpms)
		if err != nil {
			t.Fatal(err)
		}
	}
	bar := func(v float64) *float64 { return &v }

	// Car 1: pressures 21 hours before the newest position, which has none (the car slept).
	pos(1, day.Add(-40*24*time.Hour), bar(2.5)) // outside the 30-day window, never picked
	pos(1, day.Add(-21*time.Hour), bar(2.9))
	pos(1, day, nil)
	m, err := s.LatestState(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := m["tpms_updated_at"].(*time.Time)
	if !ok || got == nil || !got.Equal(day.Add(-21*time.Hour)) {
		t.Fatalf("tpms_updated_at = %v, want %v", m["tpms_updated_at"], day.Add(-21*time.Hour))
	}
	if p := m["tpms_bar"].(map[string]*float64); p["fl"] == nil || *p["fl"] != 2.9 {
		t.Fatalf("tpms_bar = %v, want 2.9 from the newest row with pressures", p)
	}

	// Car 2: the only pressures are older than 30 days, so neither field is sent.
	pos(2, day.Add(-40*24*time.Hour), bar(2.5))
	pos(2, day, nil)
	m, err = s.LatestState(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := m["tpms_bar"]; has {
		t.Fatalf("tpms_bar = %v, want absent", m["tpms_bar"])
	}
	if _, has := m["tpms_updated_at"]; has {
		t.Fatalf("tpms_updated_at = %v, want absent", m["tpms_updated_at"])
	}
}

func TestTirePressureHistory(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, latestStateSchema); err != nil {
		t.Fatal(err)
	}
	add := func(at time.Time, fl *float64, temp float64) {
		t.Helper()
		_, err := db.Exec(ctx, `
			INSERT INTO public.positions (car_id, date, latitude, longitude, battery_level, ideal_battery_range_km,
			                              outside_temp, tpms_pressure_fl, tpms_pressure_fr, tpms_pressure_rl, tpms_pressure_rr)
			VALUES (1, $1, 41, 29, 80, 400, $2, $3, 2.9, 2.9, 2.9)`, at, temp, fl)
		if err != nil {
			t.Fatal(err)
		}
	}
	bar := func(v float64) *float64 { return &v }
	// Two readings in the same hour average out; a row without pressures is ignored.
	add(day.Add(10*time.Minute), bar(2.8), 10)
	add(day.Add(40*time.Minute), bar(3.0), 12)
	_, _ = db.Exec(ctx, `INSERT INTO public.positions (car_id, date, latitude, longitude, ideal_battery_range_km)
		VALUES (1, $1, 41, 29, 400)`, day.Add(2*time.Hour))
	add(day.Add(26*time.Hour), bar(2.6), 5)

	r := Range{From: day.Add(-time.Hour), To: day.Add(48 * time.Hour)}
	items, err := s.TirePressure(ctx, 1, r, "UTC", BucketHour)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d buckets, want 2 (empty hours are left out): %+v", len(items), items)
	}
	if !items[0].At.Equal(day) || items[0].Fl == nil || *items[0].Fl < 2.899 || *items[0].Fl > 2.901 {
		t.Fatalf("first bucket = %+v, want %v with fl 2.9", items[0], day)
	}
	if items[0].OutsideTempC == nil || *items[0].OutsideTempC != 11 {
		t.Fatalf("outside temp = %v, want 11", items[0].OutsideTempC)
	}

	// Daily buckets follow the caller's time zone: 08:00 UTC is 11:00 in Istanbul, the same day.
	items, err = s.TirePressure(ctx, 1, r, "Europe/Istanbul", BucketDay)
	if err != nil {
		t.Fatal(err)
	}
	wantDay := time.Date(2026, 7, 10, 0, 0, 0, 0, time.FixedZone("TRT", 3*3600))
	if len(items) != 2 || !items[0].At.Equal(wantDay) {
		t.Fatalf("daily buckets = %+v, want first at %v", items, wantDay)
	}
}

func TestLatestStateParkedAddress(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, latestStateSchema); err != nil {
		t.Fatal(err)
	}
	// One statement per Exec: pgx sends parameterized SQL as a prepared statement.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.addresses (id, name, road, house_number, city) VALUES
		(1, NULL, 'Old Road', '1', 'Ankara'), (2, NULL, 'Bağdat Caddesi', '12', 'İstanbul')`)
	exec(`INSERT INTO public.drives (car_id, start_date, end_date, end_address_id, end_geofence_id) VALUES
		(1, $1, $2, 1, NULL),
		(1, $3, $4, 2, NULL),
		(1, $5, NULL, NULL, NULL), -- still open, ignored
		-- car 2's last drive ended inside a geofence: no address
		(2, $1, $2, 1, NULL),
		(2, $3, $4, 2, 1)`,
		day.Add(-5*time.Hour), day.Add(-4*time.Hour), day.Add(-2*time.Hour), day.Add(-time.Hour), day)
	exec(`INSERT INTO public.positions (car_id, date, latitude, longitude, battery_level, ideal_battery_range_km)
		VALUES (1, $1, 41, 29, 80, 400), (2, $1, 41, 29, 80, 400)`, day)
	m, err := s.LatestState(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := m["parked_address"].(*string); !ok || a == nil || *a != "Bağdat Caddesi 12, İstanbul" {
		t.Fatalf("parked_address = %v, want the newest finished drive's address", m["parked_address"])
	}
	if p, ok := m["parked_since"].(*time.Time); !ok || p == nil || !p.Equal(day.Add(-time.Hour)) {
		t.Fatalf("parked_since = %v, want %v", m["parked_since"], day.Add(-time.Hour))
	}

	m, err = s.LatestState(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if a := m["parked_address"].(*string); a != nil {
		t.Fatalf("parked_address = %q, want nil inside a geofence", *a)
	}
	if p := m["parked_since"].(*time.Time); p == nil || !p.Equal(day.Add(-time.Hour)) {
		t.Fatalf("parked_since = %v, want %v", p, day.Add(-time.Hour))
	}
}
