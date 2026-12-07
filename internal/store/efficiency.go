package store

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Efficiency groups drives by outside temperature, average speed and month. Consumption is
// energy-weighted (total energy / total distance), so short drives do not dominate a group.
// Energy per drive is rated range used × the car's rated efficiency, like the drive list.
const (
	tempBandC      = 5.0
	speedBandKmh   = 10.0
	speedCapKmh    = 120.0
	minDriveKm     = 1.0
	effDrivesWhere = `d.car_id = $1 AND d.end_date IS NOT NULL AND d.distance >= $2 AND d.duration_min > 0
		AND d.start_rated_range_km >= d.end_rated_range_km AND c.efficiency IS NOT NULL
		AND d.start_date >= $3 AND d.start_date < $4`
)

func (s *Store) Efficiency(ctx context.Context, carID int32, r Range, tz string) (api.Efficiency, error) {
	out := api.Efficiency{ByTemperature: []api.EfficiencyBand{}, BySpeed: []api.EfficiencyBand{}, Monthly: []api.EfficiencyMonth{}}
	base := `
		WITH d AS (
			SELECT d.distance::float8 AS km, d.duration_min, d.outside_temp_avg::float8 AS temp, d.start_date,
			       (d.start_rated_range_km - d.end_rated_range_km)::float8 * c.efficiency AS kwh
			FROM public.drives d JOIN public.cars c ON c.id = d.car_id
			WHERE ` + effDrivesWhere + `
		)`
	args := []any{carID, minDriveKm, r.From, r.To}

	var totalKm, totalKwh float64
	if err := s.db.QueryRow(ctx, base+`
		SELECT count(*), coalesce(sum(km), 0), coalesce(sum(kwh), 0) FROM d`, args...,
	).Scan(&out.Drives, &totalKm, &totalKwh); err != nil {
		return out, err
	}
	out.WhPerKm = whPerKm(totalKwh, totalKm)
	out.DistanceKm = math.Round(totalKm)

	// band runs a grouping query; $5 is the band width, $6 (optional) the open-ended cap.
	band := func(query string, width float64, open *float64) ([]api.EfficiencyBand, error) {
		qargs := append(append([]any{}, args...), width)
		if open != nil {
			qargs = append(qargs, *open)
		}
		rows, err := s.db.Query(ctx, base+query, qargs...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.EfficiencyBand, error) {
			var b api.EfficiencyBand
			var km, kwh float64
			if err := row.Scan(&b.From, &b.Drives, &km, &kwh); err != nil {
				return b, err
			}
			to := b.From + width
			if open == nil || b.From < *open {
				b.To = &to
			}
			b.DistanceKm = math.Round(km)
			b.WhPerKm = whPerKm(kwh, km)
			return b, nil
		})
	}

	var err error
	if out.ByTemperature, err = band(`
		SELECT floor(temp / $5) * $5, count(*), sum(km), sum(kwh) FROM d
		WHERE temp IS NOT NULL GROUP BY 1 ORDER BY 1`, tempBandC, nil); err != nil {
		return out, err
	}
	capKmh := speedCapKmh
	if out.BySpeed, err = band(`
		SELECT least(floor(km / duration_min * 60 / $5) * $5, $6), count(*), sum(km), sum(kwh)
		FROM d GROUP BY 1 ORDER BY 1`, speedBandKmh, &capKmh); err != nil {
		return out, err
	}

	rows, err := s.db.Query(ctx, base+`
		SELECT to_char((start_date AT TIME ZONE 'UTC') AT TIME ZONE $5, 'YYYY-MM'), count(*), sum(km), sum(kwh)
		FROM d GROUP BY 1 ORDER BY 1`, append(append([]any{}, args...), tz)...)
	if err != nil {
		return out, err
	}
	out.Monthly, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.EfficiencyMonth, error) {
		var m api.EfficiencyMonth
		var km, kwh float64
		err := row.Scan(&m.Month, &m.Drives, &km, &kwh)
		m.DistanceKm = math.Round(km)
		m.WhPerKm = whPerKm(kwh, km)
		return m, err
	})
	return out, err
}

func whPerKm(kwh, km float64) *float64 {
	if km <= 0 {
		return nil
	}
	return ptr(math.Round(kwh * 1000 / km))
}
