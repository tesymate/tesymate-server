package store

import (
	"context"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Energy is estimated like TeslaMate's Grafana dashboards: rated range delta × car efficiency.
var driveSelect = `
	SELECT d.id, d.start_date, d.end_date, d.duration_min, d.distance,
	       ` + placeLabel("sg", "sa") + `, d.start_geofence_id, d.start_address_id,
	       ` + placeLabel("eg", "ea") + `, d.end_geofence_id, d.end_address_id,
	       sp.battery_level, ep.battery_level,
	       d.start_rated_range_km::float8, d.end_rated_range_km::float8,
	       CASE WHEN c.efficiency IS NOT NULL AND d.start_rated_range_km >= d.end_rated_range_km
	            THEN ((d.start_rated_range_km - d.end_rated_range_km)::float8 * c.efficiency) END,
	       d.speed_max, d.power_max, d.outside_temp_avg::float8, d.ascent, d.descent
	FROM public.drives d
	JOIN public.cars c ON c.id = d.car_id
	LEFT JOIN public.positions sp ON sp.id = d.start_position_id
	LEFT JOIN public.positions ep ON ep.id = d.end_position_id
	LEFT JOIN public.addresses sa ON sa.id = d.start_address_id
	LEFT JOIN public.addresses ea ON ea.id = d.end_address_id
	LEFT JOIN public.geofences sg ON sg.id = d.start_geofence_id
	LEFT JOIN public.geofences eg ON eg.id = d.end_geofence_id`

func scanDrive(row pgx.CollectableRow) (api.Drive, error) {
	var d api.Drive
	var dur, speedMax, powerMax, ascent, descent *int16
	var sBat, eBat *int16
	var sGeo, sAddr, eGeo, eAddr *int32
	d.Start, d.End = &api.Place{}, &api.Place{}
	err := row.Scan(&d.Id, &d.StartDate, &d.EndDate, &dur, &d.DistanceKm,
		&d.Start.Label, &sGeo, &sAddr,
		&d.End.Label, &eGeo, &eAddr,
		&sBat, &eBat,
		&d.StartRatedRangeKm, &d.EndRatedRangeKm,
		&d.EnergyUsedKwh,
		&speedMax, &powerMax, &d.OutsideTempAvgC, &ascent, &descent)
	if err != nil {
		return d, err
	}
	d.DurationMin, d.SpeedMaxKmh, d.PowerMaxKw = intp(dur), intp(speedMax), intp(powerMax)
	d.AscentM, d.DescentM = intp(ascent), intp(descent)
	d.StartBatteryLevel, d.EndBatteryLevel = intp(sBat), intp(eBat)
	d.Start.GeofenceId, d.Start.AddressId = intp(sGeo), intp(sAddr)
	d.End.GeofenceId, d.End.AddressId = intp(eGeo), intp(eAddr)
	if d.EnergyUsedKwh != nil && d.DistanceKm != nil && *d.DistanceKm > 0.1 {
		d.EfficiencyWhPerKm = ptr(math.Round(*d.EnergyUsedKwh * 1000 / *d.DistanceKm))
	}
	return d, nil
}

func (s *Store) Drives(ctx context.Context, carID int32, r Range, cur *Cursor, limit int, f TagFilter, places PlaceFilter) (api.DrivePage, error) {
	ct, cid := keysetArgs(cur)
	tags, untagged := f.args()
	startPlaces, endPlaces, bothWays := places.args()
	rows, err := s.db.Query(ctx, driveSelect+`
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL
		  AND d.start_date >= $2 AND d.start_date < $3
		  AND (d.start_date, d.id) < ($4, $5)
		  AND `+tagFilterSQL("'drive'", "d.id", 7, 8)+` AND `+placeFilterSQL("d", 9, 10, 11)+`
		ORDER BY d.start_date DESC, d.id DESC
		LIMIT $6`, carID, r.From, r.To, ct, cid, limit+1, tags, untagged, startPlaces, endPlaces, bothWays)
	if err != nil {
		return api.DrivePage{}, err
	}
	items, err := pgx.CollectRows(rows, scanDrive)
	if err != nil {
		return api.DrivePage{}, err
	}
	page := api.DrivePage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = ptr(Cursor{T: last.StartDate, ID: last.Id}.Encode())
	}
	return page, s.annotateDrives(ctx, page.Items)
}

func (s *Store) Drive(ctx context.Context, carID int32, driveID int64, maxPoints int) (api.DriveDetail, error) {
	var out api.DriveDetail
	rows, err := s.db.Query(ctx, driveSelect+` WHERE d.car_id = $1 AND d.id = $2`, carID, driveID)
	if err != nil {
		return out, err
	}
	d, err := pgx.CollectExactlyOneRow(rows, scanDrive)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}

	// Keep every n-th point plus the last, at most maxPoints in total, so long drives stay small on mobile.
	prow, err := s.db.Query(ctx, `
		SELECT date, latitude::float8, longitude::float8, speed, power, battery_level, elevation,
		       inside_temp::float8, outside_temp::float8
		FROM (
			SELECT p.*, row_number() OVER (ORDER BY date) AS rn, count(*) OVER () AS cnt
			FROM public.positions p WHERE p.drive_id = $1
		) s
		WHERE (rn - 1) % GREATEST(1, CEIL(cnt::numeric / ($2 - 1)))::int = 0 OR rn = cnt
		ORDER BY date`, driveID, maxPoints)
	if err != nil {
		return out, err
	}
	path, err := pgx.CollectRows(prow, func(row pgx.CollectableRow) (api.DrivePoint, error) {
		var p api.DrivePoint
		var speed, power, bat, elev *int16
		err := row.Scan(&p.T, &p.Lat, &p.Lng, &speed, &power, &bat, &elev, &p.InsideTempC, &p.OutsideTempC)
		p.SpeedKmh, p.PowerKw, p.BatteryLevel, p.ElevationM = intp(speed), intp(power), intp(bat), intp(elev)
		return p, err
	})
	if err != nil {
		return out, err
	}
	ds := []api.Drive{d}
	if err := s.annotateDrives(ctx, ds); err != nil {
		return out, err
	}
	return driveDetail(ds[0], path), nil
}

func driveDetail(d api.Drive, path []api.DrivePoint) api.DriveDetail {
	return api.DriveDetail{
		Id: d.Id, StartDate: d.StartDate, EndDate: d.EndDate, DurationMin: d.DurationMin,
		DistanceKm: d.DistanceKm, Start: d.Start, End: d.End,
		StartBatteryLevel: d.StartBatteryLevel, EndBatteryLevel: d.EndBatteryLevel,
		StartRatedRangeKm: d.StartRatedRangeKm, EndRatedRangeKm: d.EndRatedRangeKm,
		EnergyUsedKwh: d.EnergyUsedKwh, EfficiencyWhPerKm: d.EfficiencyWhPerKm,
		SpeedMaxKmh: d.SpeedMaxKmh, PowerMaxKw: d.PowerMaxKw, OutsideTempAvgC: d.OutsideTempAvgC,
		AscentM: d.AscentM, DescentM: d.DescentM, Tags: d.Tags, Note: d.Note, Path: path,
	}
}

type integer interface{ ~int16 | ~int32 | ~int64 }

func intp[T integer](v *T) *int {
	if v == nil {
		return nil
	}
	return ptr(int(*v))
}
