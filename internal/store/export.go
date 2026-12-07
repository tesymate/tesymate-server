package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// ExportDrive is a drive with the odometer readings a mileage log needs.
type ExportDrive struct {
	api.Drive
	StartKm, EndKm *float64
}

// ExportDrives returns every finished drive that started in r, oldest first.
func (s *Store) ExportDrives(ctx context.Context, carID int32, r Range) ([]ExportDrive, error) {
	rows, err := s.db.Query(ctx, driveSelect+`
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
		ORDER BY d.start_date, d.id`, carID, r.From, r.To)
	if err != nil {
		return nil, err
	}
	drives, err := pgx.CollectRows(rows, scanDrive)
	if err != nil {
		return nil, err
	}
	odo := map[int64][2]*float64{}
	rows, err = s.db.Query(ctx, `
		SELECT id, start_km::float8, end_km::float8 FROM public.drives
		WHERE car_id = $1 AND end_date IS NOT NULL AND start_date >= $2 AND start_date < $3`, carID, r.From, r.To)
	if err != nil {
		return nil, err
	}
	var id int64
	var a, b *float64
	if _, err := pgx.ForEachRow(rows, []any{&id, &a, &b}, func() error {
		odo[id] = [2]*float64{a, b}
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]ExportDrive, len(drives))
	for i, d := range drives {
		o := odo[d.Id]
		out[i] = ExportDrive{Drive: d, StartKm: o[0], EndKm: o[1]}
	}
	return out, nil
}

// ExportCharge is a charging session with the charger details the list leaves out.
type ExportCharge struct {
	api.Charge
	Brand, Type, Cable *string
}

// ExportCharges returns every finished charging session that started in r, oldest first.
func (s *Store) ExportCharges(ctx context.Context, carID int32, r Range) ([]ExportCharge, error) {
	rows, err := s.db.Query(ctx, chargeSelect+`
		WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
		ORDER BY cp.start_date, cp.id`, carID, r.From, r.To)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanCharge)
	if err != nil {
		return nil, err
	}
	out := make([]ExportCharge, len(list))
	for i, c := range list {
		out[i] = ExportCharge{Charge: c.Charge, Brand: c.brand, Type: c.typ, Cable: c.cable}
	}
	return out, nil
}

type TrackPoint struct {
	Time      time.Time
	Lat, Lng  float64
	Elevation *float64
	SpeedKmh  *float64
}

// DriveTrack returns every recorded position of a drive, oldest first, and the drive's start.
func (s *Store) DriveTrack(ctx context.Context, carID int32, driveID int64) (time.Time, []TrackPoint, error) {
	var start time.Time
	if err := s.db.QueryRow(ctx, `SELECT start_date FROM public.drives WHERE id = $1 AND car_id = $2`,
		driveID, carID).Scan(&start); err != nil {
		if err == pgx.ErrNoRows {
			return start, nil, ErrNotFound
		}
		return start, nil, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT date, latitude::float8, longitude::float8, elevation::float8, speed::float8
		FROM public.positions WHERE drive_id = $1 ORDER BY date`, driveID)
	if err != nil {
		return start, nil, err
	}
	pts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TrackPoint, error) {
		var p TrackPoint
		err := row.Scan(&p.Time, &p.Lat, &p.Lng, &p.Elevation, &p.SpeedKmh)
		p.Time = p.Time.UTC()
		return p, err
	})
	return start.UTC(), pts, err
}
