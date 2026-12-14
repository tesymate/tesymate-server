package store

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Battery health follows TeslaMate's Battery Health dashboard: at the end of every charging
// session, rated range / usable battery level × 100 is the range a full battery would give, and
// that range × the car's rated efficiency estimates usable capacity.
const (
	// Battery levels are whole percents; below 50% the rounding error exceeds ±1%.
	minUsableLevel = 50
	smoothWindow   = 5
	recentWindow   = 5
)

type batterySample struct {
	date     time.Time
	range100 float64
	odometer *float64
}

func (s *Store) BatteryHealth(ctx context.Context, carID int32) (api.BatteryHealth, error) {
	var eff *float64
	if err := s.db.QueryRow(ctx, `SELECT efficiency::float8 FROM public.cars WHERE id = $1`, carID).Scan(&eff); err != nil {
		if err == pgx.ErrNoRows {
			return api.BatteryHealth{}, ErrNotFound
		}
		return api.BatteryHealth{}, err
	}

	rows, err := s.db.Query(ctx, `
		WITH last AS (
			SELECT DISTINCT ON (c.charging_process_id)
			       c.charging_process_id, c.date, c.rated_battery_range_km::float8 AS r, c.usable_battery_level AS u
			FROM public.charges c
			JOIN public.charging_processes cp ON cp.id = c.charging_process_id
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL
			ORDER BY c.charging_process_id, c.date DESC
		)
		SELECT l.date, l.r / l.u * 100, p.odometer::float8
		FROM last l
		JOIN public.charging_processes cp ON cp.id = l.charging_process_id
		LEFT JOIN public.positions p ON p.id = cp.position_id
		WHERE l.u >= $2 AND l.r IS NOT NULL
		ORDER BY l.date`, carID, minUsableLevel)
	if err != nil {
		return api.BatteryHealth{}, err
	}
	samples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (batterySample, error) {
		var b batterySample
		err := row.Scan(&b.date, &b.range100, &b.odometer)
		b.date = b.date.UTC()
		return b, err
	})
	if err != nil {
		return api.BatteryHealth{}, err
	}

	var totalAdded *float64
	if err := s.db.QueryRow(ctx, `
		SELECT sum(charge_energy_added)::float8 FROM public.charging_processes
		WHERE car_id = $1 AND end_date IS NOT NULL`, carID).Scan(&totalAdded); err != nil {
		return api.BatteryHealth{}, err
	}
	return batteryHealth(samples, eff, totalAdded), nil
}

// batteryHealth turns end-of-charge samples (oldest first) into the API response.
func batteryHealth(samples []batterySample, eff, totalAdded *float64) api.BatteryHealth {
	out := api.BatteryHealth{
		Points:              make([]api.BatteryHealthPoint, 0, len(samples)),
		Sessions:            len(samples),
		EfficiencyKwhPerKm:  eff,
		TotalEnergyAddedKwh: totalAdded,
		MinBatteryLevel:     minUsableLevel,
	}
	if len(samples) == 0 {
		return out
	}

	ranges := make([]float64, len(samples))
	for i, s := range samples {
		ranges[i] = s.range100
	}
	smoothed := rollingMedian(ranges, smoothWindow)

	capacity := func(r float64) *float64 {
		if eff == nil || *eff <= 0 {
			return nil
		}
		return ptr(round2(r * *eff))
	}
	for i, s := range samples {
		out.Points = append(out.Points, api.BatteryHealthPoint{
			Date:                s.date,
			Range100Km:          round1(s.range100),
			Range100SmoothedKm:  round1(smoothed[i]),
			CapacityKwh:         capacity(s.range100),
			CapacitySmoothedKwh: capacity(smoothed[i]),
			OdometerKm:          s.odometer,
		})
	}

	current := median(ranges[max(0, len(ranges)-recentWindow):])
	reference := slices.Max(smoothed)
	out.FirstDate = &samples[0].date
	out.CurrentRange100Km = ptr(round1(current))
	out.ReferenceRange100Km = ptr(round1(reference))
	out.CurrentCapacityKwh = capacity(current)
	out.ReferenceCapacityKwh = capacity(reference)
	out.DegradationPercent = ptr(round1(max(0, (reference-current)/reference*100)))
	if totalAdded != nil && out.ReferenceCapacityKwh != nil && *out.ReferenceCapacityKwh > 0 {
		out.Cycles = ptr(round1(*totalAdded / *out.ReferenceCapacityKwh))
	}
	return out
}

// rollingMedian smooths with a centered window (shrinking at the edges).
func rollingMedian(v []float64, window int) []float64 {
	out := make([]float64, len(v))
	half := window / 2
	for i := range v {
		out[i] = median(v[max(0, i-half):min(len(v), i+half+1)])
	}
	return out
}

func median(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	n := len(s)
	if n == 0 {
		return math.NaN()
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
