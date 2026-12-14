package store

import (
	"context"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// YearReview puts a calendar year (in tz) together from the daily totals, charging statistics,
// places and the longest and fastest drives.
func (s *Store) YearReview(ctx context.Context, carID int32, year int, tz string) (api.YearReview, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return api.YearReview{}, err
	}
	r := Range{
		From: time.Date(year, 1, 1, 0, 0, 0, 0, loc).UTC(),
		To:   time.Date(year+1, 1, 1, 0, 0, 0, 0, loc).UTC(),
	}

	days, err := s.StatsDaily(ctx, carID, r, tz, BucketDay)
	if err != nil {
		return api.YearReview{}, err
	}
	out := yearReview(year, days)

	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT extract(year FROM (start_date AT TIME ZONE 'UTC') AT TIME ZONE $2)::int AS y
		FROM public.drives WHERE car_id = $1 ORDER BY y DESC`, carID, tz)
	if err != nil {
		return out, err
	}
	if out.AvailableYears, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return out, err
	}

	cs, err := s.ChargingStats(ctx, carID, r, tz)
	if err != nil {
		return out, err
	}
	out.DcCharges = cs.Dc.Sessions
	out.AcEnergyKwh = ptr(round1(cs.Ac.EnergyAddedKwh))
	out.DcEnergyKwh = ptr(round1(cs.Dc.EnergyAddedKwh))
	out.ChargingMinutes = ptr(cs.All.DurationMin)

	pd, err := s.ParkedDrain(ctx, carID, r, tz)
	if err != nil {
		return out, err
	}
	out.MonthlyParkedKm = ptr(monthlyParked(year, pd.Monthly))
	if pd.Periods > 0 {
		out.ParkedRangeLostKm = ptr(round1(pd.RangeLostKm))
		out.ParkedKmPerDay = pd.KmPerDay
	}

	if err := s.yearReviewStory(ctx, carID, r, tz, &out); err != nil {
		return out, err
	}

	pl, err := s.Places(ctx, carID, r)
	if err != nil {
		return out, err
	}
	out.PlacesVisited = pl.TotalPlaces
	if len(pl.Places) > 0 {
		out.HomePlace = &pl.Places[0].Label
	}
	if len(pl.Places) > 1 {
		out.FavoritePlace = &api.YearReviewPlace{Label: pl.Places[1].Label, Visits: pl.Places[1].Visits}
	}

	for _, q := range []struct {
		order string
		dst   **api.Drive
		where string
	}{
		{"d.distance DESC", &out.LongestDrive, ""},
		{"d.speed_max DESC NULLS LAST", &out.FastestDrive, ""},
		// Short hops start with a cold cabin sensor reading; a real drive is a fairer record.
		{"d.outside_temp_avg ASC", &out.ColdestDrive, " AND d.outside_temp_avg IS NOT NULL AND d.distance >= 5"},
	} {
		rows, err := s.db.Query(ctx, driveSelect+`
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3`+q.where+`
			ORDER BY `+q.order+`, d.start_date LIMIT 1`, carID, r.From, r.To)
		if err != nil {
			return out, err
		}
		list, err := pgx.CollectRows(rows, scanDrive)
		if err != nil {
			return out, err
		}
		if len(list) > 0 {
			*q.dst = &list[0]
		}
	}
	return out, nil
}

// yearReview sums the year's daily totals.
func yearReview(year int, days []api.StatsDay) api.YearReview {
	out := api.YearReview{Year: year, AvailableYears: []int{}, MonthlyKm: make([]float64, 12)}
	first := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	daily := make([]float64, first.AddDate(1, 0, 0).Sub(first)/(24*time.Hour))
	var monthUsed, monthKm [12]float64
	var monthHasUsed [12]bool
	var used, cost float64
	var hasUsed, hasCost bool
	var best *api.StatsDay
	for i := range days {
		d := &days[i]
		if t := d.Date.Time; t.Year() == year {
			daily[t.YearDay()-1] += d.DistanceKm
			if d.EnergyUsedKwh != nil && d.DistanceKm > 0 {
				monthUsed[t.Month()-1] += *d.EnergyUsedKwh
				monthKm[t.Month()-1] += d.DistanceKm
				monthHasUsed[t.Month()-1] = true
			}
		}
		out.Drives += d.Drives
		out.DistanceKm += d.DistanceKm
		out.DrivingMinutes += d.DurationMin
		out.Charges += d.Charges
		out.EnergyAddedKwh += d.EnergyAddedKwh
		if d.EnergyUsedKwh != nil {
			used += *d.EnergyUsedKwh
			hasUsed = true
		}
		if d.Cost != nil {
			cost += *d.Cost
			hasCost = true
		}
		if d.DistanceKm > 0 {
			out.DaysDriven++
			if best == nil || d.DistanceKm > best.DistanceKm {
				best = d
			}
		}
		if m := d.Date.Time.Month(); d.Date.Time.Year() == year {
			out.MonthlyKm[m-1] += d.DistanceKm
		}
	}
	for i, v := range out.MonthlyKm {
		out.MonthlyKm[i] = round1(v)
		if v > 0 && (out.BusiestMonth == nil || v > out.MonthlyKm[*out.BusiestMonth-1]) {
			out.BusiestMonth = ptr(i + 1)
		}
	}
	for i := range daily {
		daily[i] = round1(daily[i])
	}
	out.DailyKm = &daily
	monthly := make([]*float64, 12)
	for i := range monthly {
		if monthHasUsed[i] {
			monthly[i] = whPerKm(monthUsed[i], monthKm[i])
		}
	}
	out.MonthlyWhPerKm = &monthly
	out.DistanceKm = round1(out.DistanceKm)
	out.EnergyAddedKwh = round1(out.EnergyAddedKwh)
	if hasUsed {
		out.EnergyUsedKwh = ptr(round1(used))
		out.WhPerKm = whPerKm(used, out.DistanceKm)
	}
	if hasCost {
		out.Cost = ptr(round2(cost))
	}
	if best != nil {
		out.BusiestDay = &api.YearReviewDay{Date: best.Date, DistanceKm: round1(best.DistanceKm)}
	}
	return out
}

// monthlyParked turns the drain's "YYYY-MM" groups into twelve values for the year.
func monthlyParked(year int, groups []api.ParkedDrainGroup) []float64 {
	out := make([]float64, 12)
	prefix := strconv.Itoa(year) + "-"
	for _, g := range groups {
		if g.Key == nil || len(*g.Key) != 7 || (*g.Key)[:5] != prefix {
			continue
		}
		if m, err := strconv.Atoi((*g.Key)[5:]); err == nil && m >= 1 && m <= 12 {
			out[m-1] += g.RangeLostKm
		}
	}
	for i := range out {
		out[i] = round1(out[i])
	}
	return out
}

// circularMinute averages times of day on a circle, so 23:30 and 00:30 average to midnight
// instead of noon. sin and cos are the means of the angles; nil when they cancel out.
func circularMinute(sin, cos float64) *int {
	if math.Hypot(sin, cos) < 1e-6 {
		return nil
	}
	a := math.Atan2(sin, cos)
	if a < 0 {
		a += 2 * math.Pi
	}
	m := int(math.Round(a/(2*math.Pi)*1440)) % 1440
	return &m
}

// yearReviewStory adds the records and rankings the story slides need.
func (s *Store) yearReviewStory(ctx context.Context, carID int32, r Range, tz string, out *api.YearReview) error {
	rows, err := s.db.Query(ctx, chargeSelect+`
		WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
		  AND cp.charge_energy_added IS NOT NULL
		ORDER BY cp.charge_energy_added DESC, cp.start_date LIMIT 1`, carID, r.From, r.To)
	if err != nil {
		return err
	}
	big, err := pgx.CollectRows(rows, scanCharge)
	if err != nil {
		return err
	}
	if len(big) > 0 {
		out.BiggestCharge = &big[0].Charge
	}

	var sin, cos *float64
	err = s.db.QueryRow(ctx, `
		SELECT avg(sin(a)), avg(cos(a)) FROM (
			SELECT extract(epoch FROM ((cp.start_date AT TIME ZONE 'UTC') AT TIME ZONE $4)::time)
			       / 86400 * 2 * pi() AS a
			FROM public.charging_processes cp
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
		) t`, carID, r.From, r.To, tz).Scan(&sin, &cos)
	if err != nil {
		return err
	}
	if sin != nil && cos != nil {
		out.TypicalChargeMinute = circularMinute(*sin, *cos)
	}

	rows, err = s.db.Query(ctx, `
		SELECT `+placeLabel("g", "a")+` AS label, count(*)::int, coalesce(sum(d.distance), 0)::float8
		FROM public.drives d
		LEFT JOIN public.addresses a ON a.id = d.end_address_id
		LEFT JOIN public.geofences g ON g.id = d.end_geofence_id
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
		GROUP BY 1 HAVING `+placeLabel("g", "a")+` IS NOT NULL
		ORDER BY 2 DESC, 3 DESC, 1 LIMIT 5`, carID, r.From, r.To)
	if err != nil {
		return err
	}
	places, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.YearReviewDestination, error) {
		var p api.YearReviewDestination
		err := row.Scan(&p.Label, &p.Arrivals, &p.DistanceKm)
		p.DistanceKm = round1(p.DistanceKm)
		return p, err
	})
	if err != nil {
		return err
	}
	out.TopPlaces = &places

	rows, err = s.db.Query(ctx, `
		SELECT `+placeLabel("g", "a")+` AS label, count(*)::int,
		       coalesce(sum(cp.charge_energy_added), 0)::float8, avg(cp.duration_min)::float8
		FROM public.charging_processes cp
		LEFT JOIN public.addresses a ON a.id = cp.address_id
		LEFT JOIN public.geofences g ON g.id = cp.geofence_id
		WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
		  AND EXISTS (SELECT 1 FROM public.charges c
		              WHERE c.charging_process_id = cp.id AND c.fast_charger_present)
		GROUP BY 1 HAVING `+placeLabel("g", "a")+` IS NOT NULL
		ORDER BY 2 DESC, 3 DESC, 1 LIMIT 3`, carID, r.From, r.To)
	if err != nil {
		return err
	}
	chargers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.YearReviewCharger, error) {
		var c api.YearReviewCharger
		err := row.Scan(&c.Label, &c.Sessions, &c.EnergyAddedKwh, &c.AvgMinutes)
		c.EnergyAddedKwh = round1(c.EnergyAddedKwh)
		if c.AvgMinutes != nil {
			c.AvgMinutes = ptr(math.Round(*c.AvgMinutes))
		}
		return c, err
	})
	if err != nil {
		return err
	}
	out.TopFastChargers = &chargers
	return nil
}
