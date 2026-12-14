package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// BucketHour is the tire pressure bucket for short ranges.
const BucketHour = "hour"

// maxHourlySpan is the longest range that still gets hourly tire buckets: 8 days is at most 192
// points, enough detail for a week view and small enough for a phone.
const maxHourlySpan = 8 * 24 * time.Hour

// TireBucket picks hourly buckets for ranges up to 8 days and daily ones beyond.
func TireBucket(r Range) string {
	if r.To.Sub(r.From) <= maxHourlySpan {
		return BucketHour
	}
	return BucketDay
}

// TirePressure returns the average pressure per wheel and the outside temperature per bucket,
// only for buckets with a reading. Buckets are truncated in tz (TeslaMate timestamps are naive
// UTC) and returned as instants.
//
// TeslaMate writes the pressures on the same positions rows as the battery values, so the
// predicate on ideal_battery_range_km lets Postgres use the partial (car_id, date) index instead
// of scanning every position; rows without range data carry no pressures either.
func (s *Store) TirePressure(ctx context.Context, carID int32, r Range, tz, bucket string) ([]api.TirePressurePoint, error) {
	rows, err := s.db.Query(ctx, `
		SELECT date_trunc($5, (p.date AT TIME ZONE 'UTC') AT TIME ZONE $4) AT TIME ZONE $4 AS at,
		       avg(p.tpms_pressure_fl)::float8, avg(p.tpms_pressure_fr)::float8,
		       avg(p.tpms_pressure_rl)::float8, avg(p.tpms_pressure_rr)::float8,
		       avg(p.outside_temp)::float8
		FROM public.positions p
		WHERE p.car_id = $1 AND p.ideal_battery_range_km IS NOT NULL
		  AND p.date >= $2 AND p.date < $3
		  AND (p.tpms_pressure_fl IS NOT NULL OR p.tpms_pressure_fr IS NOT NULL
		       OR p.tpms_pressure_rl IS NOT NULL OR p.tpms_pressure_rr IS NOT NULL)
		GROUP BY 1
		ORDER BY 1`, carID, r.From, r.To, tz, bucket)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.TirePressurePoint, error) {
		var p api.TirePressurePoint
		err := row.Scan(&p.At, &p.Fl, &p.Fr, &p.Rl, &p.Rr, &p.OutsideTempC)
		p.At = p.At.UTC()
		return p, err
	})
	if items == nil {
		items = []api.TirePressurePoint{}
	}
	return items, err
}
