package store

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/tesymate/tesymate-server/internal/api"
)

const (
	BucketWeek        = "week"
	maxAnalyticsBucks = 1000
)

// AnalyticsQuery describes one drive analytics request. From and To are nil when the caller
// left them open: buckets then start at the first matching drive and end now.
type AnalyticsQuery struct {
	From, To  *time.Time
	Loc       *time.Location
	Bucket    string // day, week or month
	WeekStart time.Weekday
	Tags      TagFilter
	Places    PlaceFilter // its At for charge and parked analytics, the rest for drive analytics
	Charger   string      // charge analytics only: ChargerAC, ChargerDC or "" for both
}

// analyticsDrive is the per-drive input of the aggregation. Start is UTC.
type analyticsDrive struct {
	Start    time.Time
	Km       float64
	Min      int
	Kwh      *float64
	Temp     *float64
	SpeedMax *int
}

// DriveAnalytics loads the matching drives in one query on public.drives (a few thousand rows a
// year, read through the car_id index) and aggregates them in Go: per-bucket totals, the speed
// and temperature bands and an estimated cost. public.positions is never read.
func (s *Store) DriveAnalytics(ctx context.Context, carID int32, q AnalyticsQuery, now time.Time) (api.DriveAnalytics, error) {
	r, err := OpenRange(q.From, q.To)
	if err != nil {
		return api.DriveAnalytics{}, err
	}
	tags, untagged := q.Tags.args()
	startPlaces, endPlaces, bothWays := q.Places.args()
	rows, err := s.db.Query(ctx, `
		SELECT d.start_date, COALESCE(d.distance, 0)::float8, COALESCE(d.duration_min, 0)::int,
		       CASE WHEN c.efficiency IS NOT NULL AND d.start_rated_range_km >= d.end_rated_range_km
		            THEN (d.start_rated_range_km - d.end_rated_range_km)::float8 * c.efficiency END,
		       d.outside_temp_avg::float8, d.speed_max::int
		FROM public.drives d JOIN public.cars c ON c.id = d.car_id
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
		  AND `+tagFilterSQL("'drive'", "d.id", 4, 5)+` AND `+placeFilterSQL("d", 6, 7, 8)+`
		ORDER BY d.start_date`, carID, r.From, r.To, tags, untagged, startPlaces, endPlaces, bothWays)
	if err != nil {
		return api.DriveAnalytics{}, err
	}
	drives, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (analyticsDrive, error) {
		var d analyticsDrive
		err := row.Scan(&d.Start, &d.Km, &d.Min, &d.Kwh, &d.Temp, &d.SpeedMax)
		d.Start = d.Start.UTC()
		return d, err
	})
	if err != nil {
		return api.DriveAnalytics{}, err
	}
	basis, err := s.costBasis(ctx, carID, r)
	if err != nil {
		return api.DriveAnalytics{}, err
	}
	return aggregateDrives(drives, q, basis, now)
}

// costBasis is the price per kWh added of the car's finished charges with a cost in the range,
// or of all of them when the range has none. Free charges (cost 0) count: they lower the price.
func (s *Store) costBasis(ctx context.Context, carID int32, r Range) (api.DriveCostBasis, error) {
	query := func(all bool) (api.DriveCostBasis, error) {
		var b api.DriveCostBasis
		var cost, added *float64
		err := s.db.QueryRow(ctx, `
			SELECT count(*), sum(cost)::float8, sum(charge_energy_added)::float8
			FROM public.charging_processes
			WHERE car_id = $1 AND end_date IS NOT NULL AND cost IS NOT NULL AND charge_energy_added > 0
			  AND ($4 OR (start_date >= $2 AND start_date < $3))`, carID, r.From, r.To, all,
		).Scan(&b.CostedCharges, &cost, &added)
		if err == nil && cost != nil && added != nil && *added > 0 {
			b.PricePerKwh = ptr(math.Round(*cost / *added * 10000) / 10000)
			src := api.Range
			if all {
				src = api.AllTime
			}
			b.Source = &src
		}
		return b, err
	}
	b, err := query(false)
	if err != nil || b.PricePerKwh != nil {
		return b, err
	}
	return query(true)
}

// bucketStart returns the local midnight that starts t's bucket.
func bucketStart(t time.Time, loc *time.Location, bucket string, weekStart time.Weekday) time.Time {
	l := t.In(loc)
	switch bucket {
	case BucketMonth:
		return time.Date(l.Year(), l.Month(), 1, 0, 0, 0, 0, loc)
	case BucketWeek:
		back := (int(l.Weekday()) - int(weekStart) + 7) % 7
		return time.Date(l.Year(), l.Month(), l.Day()-back, 0, 0, 0, 0, loc)
	default:
		return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
	}
}

func nextBucket(b time.Time, bucket string) time.Time {
	switch bucket {
	case BucketMonth:
		return b.AddDate(0, 1, 0)
	case BucketWeek:
		return b.AddDate(0, 0, 7)
	default:
		return b.AddDate(0, 0, 1)
	}
}

// acc sums drives for a bucket, the totals or a band.
type acc struct {
	drives          int
	km              float64
	min             int
	kwh             float64
	hasKwh          bool
	effKm, effKwh   float64 // drives that count for consumption (see effEligible)
	speedKm, speedH float64 // drives with a driving time, for the average speed
	maxSpeed        *int
}

// effEligible matches GET /efficiency: at least 1 km, a driving time and known energy.
func effEligible(d analyticsDrive) bool { return d.Km >= minDriveKm && d.Min > 0 && d.Kwh != nil }

func (a *acc) add(d analyticsDrive) {
	a.drives++
	a.km += d.Km
	a.min += d.Min
	if d.Kwh != nil {
		a.kwh += *d.Kwh
		a.hasKwh = true
	}
	if effEligible(d) {
		a.effKm += d.Km
		a.effKwh += *d.Kwh
	}
	if d.Min > 0 {
		a.speedKm += d.Km
		a.speedH += float64(d.Min) / 60
	}
	if d.SpeedMax != nil && (a.maxSpeed == nil || *d.SpeedMax > *a.maxSpeed) {
		a.maxSpeed = ptr(*d.SpeedMax)
	}
}

func (a *acc) energy() *float64 {
	if !a.hasKwh {
		return nil
	}
	return ptr(round2(a.kwh))
}

func (a *acc) avgSpeed() *float64 {
	if a.speedH <= 0 {
		return nil
	}
	return ptr(math.Round(a.speedKm/a.speedH*10) / 10)
}

func (a *acc) cost(price *float64) *float64 {
	if price == nil || !a.hasKwh {
		return nil
	}
	return ptr(round2(a.kwh * *price))
}

// aggregateDrives turns the drives (sorted by start) into the response. It is separate from the
// query so it can be tested without a database.
func aggregateDrives(drives []analyticsDrive, q AnalyticsQuery, basis api.DriveCostBasis, now time.Time) (api.DriveAnalytics, error) {
	out := api.DriveAnalytics{
		Tz: q.Loc.String(), Bucket: api.DriveAnalyticsBucket(q.Bucket), CostBasis: basis,
		Buckets: []api.DriveAnalyticsPeriod{}, BySpeed: []api.EfficiencyBand{}, ByTemperature: []api.EfficiencyBand{},
	}
	price := basis.PricePerKwh

	var first *time.Time
	if len(drives) > 0 {
		first = &drives[0].Start
	}
	buckets, err := bucketSpan(q, first, now)
	if err != nil {
		return out, err
	}
	accs := make([]acc, len(buckets))
	index := bucketIndex(buckets)

	var total acc
	temps, speeds := map[float64]*acc{}, map[float64]*acc{}
	band := func(m map[float64]*acc, key float64, d analyticsDrive) {
		if m[key] == nil {
			m[key] = &acc{}
		}
		m[key].add(d)
	}
	for _, d := range drives {
		total.add(d)
		if i, ok := index[bucketStart(d.Start, q.Loc, q.Bucket, q.WeekStart)]; ok {
			accs[i].add(d)
		}
		if !effEligible(d) {
			continue
		}
		if d.Temp != nil {
			band(temps, math.Floor(*d.Temp/tempBandC)*tempBandC, d)
		}
		band(speeds, math.Min(math.Floor(d.Km/float64(d.Min)*60/speedBandKmh)*speedBandKmh, speedCapKmh), d)
	}

	for i, b := range buckets {
		a := &accs[i]
		out.Buckets = append(out.Buckets, api.DriveAnalyticsPeriod{
			Date:   bucketDate(b),
			Drives: a.drives, DistanceKm: round1(a.km), DurationMin: a.min,
			EnergyUsedKwh: a.energy(), WhPerKm: whPerKm(a.effKwh, a.effKm),
			AvgSpeedKmh: a.avgSpeed(), MaxSpeedKmh: a.maxSpeed, Cost: a.cost(price),
		})
	}
	out.Totals = api.DriveAnalyticsTotals{
		Drives: total.drives, DistanceKm: round1(total.km), DurationMin: total.min,
		EnergyUsedKwh: total.energy(), WhPerKm: whPerKm(total.effKwh, total.effKm),
		AvgSpeedKmh: total.avgSpeed(), MaxSpeedKmh: total.maxSpeed, Cost: total.cost(price),
	}
	if out.Totals.Cost != nil && total.km > 0 {
		out.Totals.CostPerKm = ptr(math.Round(*out.Totals.Cost/total.km*1000) / 1000)
	}
	out.ByTemperature = bands(temps, tempBandC, nil)
	capKmh := speedCapKmh
	out.BySpeed = bands(speeds, speedBandKmh, &capKmh)
	return out, nil
}

// bucketSpan lists the bucket starts from the requested start (or the first record) up to the
// requested end or now, whichever is earlier, so a "this year" range does not end in empty
// future months. It refuses more than maxAnalyticsBucks buckets.
func bucketSpan(q AnalyticsQuery, first *time.Time, now time.Time) ([]time.Time, error) {
	var start time.Time
	switch {
	case q.From != nil:
		start = *q.From
	case first != nil:
		start = *first
	default:
		return nil, nil
	}
	end := now
	if q.To != nil && q.To.Before(end) {
		end = *q.To
	}
	var buckets []time.Time
	for b := bucketStart(start, q.Loc, q.Bucket, q.WeekStart); b.Before(end); b = nextBucket(b, q.Bucket) {
		if len(buckets) == maxAnalyticsBucks {
			return nil, invalid("the range spans more than %d %s buckets; use a larger bucket", maxAnalyticsBucks, q.Bucket)
		}
		buckets = append(buckets, b)
	}
	return buckets, nil
}

func bucketIndex(buckets []time.Time) map[time.Time]int {
	index := make(map[time.Time]int, len(buckets))
	for i, b := range buckets {
		index[b] = i
	}
	return index
}

// bucketDate is a bucket start as the calendar day it names.
func bucketDate(b time.Time) openapi_types.Date {
	return openapi_types.Date{Time: time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)}
}

// bands sorts grouped drives into EfficiencyBand rows like GET /efficiency does.
func bands(m map[float64]*acc, width float64, open *float64) []api.EfficiencyBand {
	keys := make([]float64, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]api.EfficiencyBand, 0, len(keys))
	for _, k := range keys {
		a := m[k]
		b := api.EfficiencyBand{From: k, Drives: a.drives, DistanceKm: math.Round(a.effKm), WhPerKm: whPerKm(a.effKwh, a.effKm)}
		if open == nil || k < *open {
			b.To = ptr(k + width)
		}
		out = append(out, b)
	}
	return out
}
