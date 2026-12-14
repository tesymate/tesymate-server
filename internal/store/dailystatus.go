package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// DailyStatus is what the daily summary notification reads from the database: where
// the last drive ended, when, and the car's last temperature reading with its time.
type DailyStatus struct {
	Place             string
	ParkedSince       *time.Time
	TempsAt           *time.Time
	InsideC, OutsideC *float64
}

// DailyStatus returns the car's parking place and last temperatures. A car without drives or
// positions returns empty fields, not an error.
func (s *Store) DailyStatus(ctx context.Context, carID int32) (DailyStatus, error) {
	var out DailyStatus
	var place *string
	err := s.db.QueryRow(ctx, `
		SELECT `+placeLabel("g", "a")+`, d.end_date
		FROM public.drives d
		LEFT JOIN public.addresses a ON a.id = d.end_address_id
		LEFT JOIN public.geofences g ON g.id = d.end_geofence_id
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL
		ORDER BY d.end_date DESC LIMIT 1`, carID,
	).Scan(&place, &out.ParkedSince)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	if place != nil {
		out.Place = *place
	}
	// Same predicate as LatestState: it matches TeslaMate's partial index on positions.
	var at time.Time
	err = s.db.QueryRow(ctx, `
		SELECT p.date, p.inside_temp::float8, p.outside_temp::float8
		FROM public.positions p
		WHERE p.car_id = $1 AND p.ideal_battery_range_km IS NOT NULL
		  AND (p.inside_temp IS NOT NULL OR p.outside_temp IS NOT NULL)
		ORDER BY p.date DESC LIMIT 1`, carID,
	).Scan(&at, &out.InsideC, &out.OutsideC)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return out, nil
	case err != nil:
		return out, err
	}
	out.TempsAt = &at
	return out, nil
}
