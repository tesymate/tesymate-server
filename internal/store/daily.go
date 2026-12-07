package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Buckets for StatsDaily. A month bucket lets long custom ranges stay small on mobile: ten
// years are about 120 rows instead of 3650.
const (
	BucketDay   = "day"
	BucketMonth = "month"
)

const (
	maxDailyDays   = 366
	maxMonthlyDays = 3660
)

var (
	ErrRangeTooLong      = errors.New("range may span at most 366 days with bucket=day")
	ErrMonthRangeTooLong = errors.New("range may span at most 3660 days with bucket=month")
	ErrBadBucket         = errors.New("bucket must be 'day' or 'month'")
)

// ParseBucket validates the optional bucket parameter; empty means day.
func ParseBucket(s *string) (string, error) {
	if s == nil || *s == "" {
		return BucketDay, nil
	}
	if *s != BucketDay && *s != BucketMonth {
		return "", ErrBadBucket
	}
	return *s, nil
}

// DailyRange resolves [from, to) for per-day stats. Without explicit bounds it
// covers the last 30 local days including today, aligned to midnight in loc.
func DailyRange(from, to *time.Time, loc *time.Location, now time.Time, bucket string) (Range, error) {
	if err := checkBounds(from, to); err != nil {
		return Range{}, err
	}
	local := now.In(loc)
	tomorrow := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	r := Range{To: tomorrow.UTC(), From: tomorrow.AddDate(0, 0, -30).UTC()}
	if to != nil {
		r.To = to.UTC()
		if from == nil {
			r.From = r.To.AddDate(0, 0, -30)
		}
	}
	if from != nil {
		r.From = from.UTC()
	}
	if !r.From.Before(r.To) {
		return r, ErrBadRange
	}
	if bucket == BucketMonth {
		if r.To.Sub(r.From) > maxMonthlyDays*24*time.Hour {
			return r, ErrMonthRangeTooLong
		}
	} else if r.To.Sub(r.From) > maxDailyDays*24*time.Hour {
		return r, ErrRangeTooLong
	}
	return r, nil
}

// StatsDaily returns one row per local calendar day (or month), including empty ones.
// TeslaMate timestamps are naive UTC, so they are converted with
// "AT TIME ZONE 'UTC' AT TIME ZONE tz" before truncating to the bucket. A month row is dated
// on the 1st even when the range starts later in that month.
//
// TeslaMate indexes drives and charging_processes by car_id only, not by start_date. Both tables
// hold one row per drive or charge (tens of thousands after years), so the car_id index plus a
// start_date filter stays in the low milliseconds; positions, the big table, is never read here.
func (s *Store) StatsDaily(ctx context.Context, carID int32, r Range, tz, bucket string) ([]api.StatsDay, error) {
	rows, err := s.db.Query(ctx, `
		WITH days AS (
			SELECT d::date AS day
			FROM generate_series(
				date_trunc($5, ($2::timestamp AT TIME ZONE 'UTC') AT TIME ZONE $4),
				date_trunc($5, (($3::timestamp - interval '1 microsecond') AT TIME ZONE 'UTC') AT TIME ZONE $4),
				('1 ' || $5)::interval) AS d
		),
		dr AS (
			SELECT date_trunc($5, (d.start_date AT TIME ZONE 'UTC') AT TIME ZONE $4)::date AS day,
			       count(*) AS n, sum(d.distance) AS dist, sum(d.duration_min) AS dur,
			       sum(CASE WHEN d.start_rated_range_km >= d.end_rated_range_km
			                THEN (d.start_rated_range_km - d.end_rated_range_km)::float8 * c.efficiency END) AS energy
			FROM public.drives d JOIN public.cars c ON c.id = d.car_id
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
			GROUP BY 1
		),
		ch AS (
			SELECT date_trunc($5, (start_date AT TIME ZONE 'UTC') AT TIME ZONE $4)::date AS day,
			       count(*) AS n, sum(charge_energy_added)::float8 AS added, sum(cost)::float8 AS cost
			FROM public.charging_processes
			WHERE car_id = $1 AND end_date IS NOT NULL AND start_date >= $2 AND start_date < $3
			GROUP BY 1
		)
		SELECT days.day, COALESCE(dr.n, 0), COALESCE(dr.dist, 0), COALESCE(dr.dur, 0)::int, dr.energy,
		       COALESCE(ch.n, 0), COALESCE(ch.added, 0), ch.cost
		FROM days
		LEFT JOIN dr USING (day)
		LEFT JOIN ch USING (day)
		ORDER BY days.day`, carID, r.From, r.To, tz, bucket)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.StatsDay, error) {
		var d api.StatsDay
		var day time.Time
		var drives, charges int64
		err := row.Scan(&day, &drives, &d.DistanceKm, &d.DurationMin, &d.EnergyUsedKwh, &charges, &d.EnergyAddedKwh, &d.Cost)
		d.Date = openapi_types.Date{Time: day}
		d.Drives, d.Charges = int(drives), int(charges)
		return d, err
	})
}
