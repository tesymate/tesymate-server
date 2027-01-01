package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// parkedSpot is one parked period: from the end of a drive to the start of the next (or now).
type parkedSpot struct {
	driveID    int64
	start, end time.Time
	open       bool
	charged    bool
	lostKm     *float64 // nil when a charge happened in between or a reading is missing
	place      *string
	geo, addr  *int32
	lat, lng   *float64
}

func (p parkedSpot) minutes() int { return int(p.end.Sub(p.start).Minutes()) }

// parkedSpots lists the car's parked periods that started in the range at any of the places (all
// without places), oldest first, or newest first with a limit (limit > 0). Read from public.drives
// with a window over the car's drives (a few thousand rows); public.positions is read by id for the end points only.
func (s *Store) parkedSpots(ctx context.Context, carID int32, r Range, limit int, at []string) ([]parkedSpot, *float64, error) {
	var eff *float64
	if err := s.db.QueryRow(ctx, `SELECT efficiency::float8 FROM public.cars WHERE id = $1`, carID).Scan(&eff); err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	order, lim := "ASC", "ALL"
	args := []any{carID, r.From, r.To, placesArg(at)}
	if limit > 0 {
		order, lim = "DESC", "$5"
		args = append(args, limit)
	}
	rows, err := s.db.Query(ctx, `
		WITH dr AS (
			SELECT d.id, d.car_id, d.end_date, d.end_rated_range_km::float8 AS r0, d.end_position_id,
			       d.end_geofence_id, d.end_address_id,
			       lead(d.start_date) OVER w AS next_start,
			       lead(d.start_rated_range_km::float8) OVER w AS r1
			FROM public.drives d
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL
			WINDOW w AS (ORDER BY d.start_date, d.id)
		), pk AS (
			SELECT dr.*, EXISTS (
				SELECT 1 FROM public.charging_processes cp
				WHERE cp.car_id = dr.car_id AND cp.start_date >= dr.end_date
				  AND (dr.next_start IS NULL OR cp.start_date < dr.next_start)) AS charged
			FROM dr WHERE dr.end_date >= $2 AND dr.end_date < $3
			  AND `+atPlaceSQL("dr.end_geofence_id", "dr.end_address_id", 4)+`
		)
		SELECT pk.id, pk.end_date, coalesce(pk.next_start, now()), pk.next_start IS NULL, pk.charged,
		       CASE WHEN NOT pk.charged AND pk.r0 IS NOT NULL AND pk.r1 IS NOT NULL THEN greatest(pk.r0 - pk.r1, 0) END,
		       `+placeLabel("g", "a")+`, pk.end_geofence_id, pk.end_address_id,
		       p.latitude::float8, p.longitude::float8
		FROM pk
		LEFT JOIN public.positions p ON p.id = pk.end_position_id
		LEFT JOIN public.addresses a ON a.id = pk.end_address_id
		LEFT JOIN public.geofences g ON g.id = pk.end_geofence_id
		ORDER BY pk.end_date `+order+`, pk.id `+order+`
		LIMIT `+lim, args...)
	if err != nil {
		return nil, nil, err
	}
	spots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parkedSpot, error) {
		var p parkedSpot
		err := row.Scan(&p.driveID, &p.start, &p.end, &p.open, &p.charged, &p.lostKm,
			&p.place, &p.geo, &p.addr, &p.lat, &p.lng)
		p.start, p.end = p.start.UTC(), p.end.UTC()
		return p, err
	})
	return spots, eff, err
}

// ParkedAnalytics aggregates the parked periods that started in the range per bucket, with the
// estimated cost of the energy lost at the range's charge price.
func (s *Store) ParkedAnalytics(ctx context.Context, carID int32, q AnalyticsQuery, now time.Time) (api.ParkedAnalytics, error) {
	r, err := OpenRange(q.From, q.To)
	if err != nil {
		return api.ParkedAnalytics{}, err
	}
	spots, eff, err := s.parkedSpots(ctx, carID, r, 0, q.Places.At)
	if err != nil {
		return api.ParkedAnalytics{}, err
	}
	basis, err := s.costBasis(ctx, carID, r)
	if err != nil {
		return api.ParkedAnalytics{}, err
	}
	return aggregateParked(spots, eff, q, basis, now)
}

type parkedAcc struct {
	parks, min, measured int
	lostKm               float64
}

func (a *parkedAcc) add(p parkedSpot) {
	a.parks++
	a.min += p.minutes()
	if p.lostKm != nil {
		a.measured++
		a.lostKm += *p.lostKm
	}
}

func (a *parkedAcc) figures(eff, price *float64) (km, kwh, cost *float64) {
	if a.measured == 0 {
		return nil, nil, nil
	}
	km = ptr(round1(a.lostKm))
	if eff != nil {
		kwh = ptr(round2(a.lostKm * *eff))
		if price != nil {
			cost = ptr(round2(a.lostKm * *eff * *price))
		}
	}
	return km, kwh, cost
}

// aggregateParked turns the periods (oldest first) into the response; separate from the query
// so it can be tested without a database.
func aggregateParked(spots []parkedSpot, eff *float64, q AnalyticsQuery, basis api.DriveCostBasis, now time.Time) (api.ParkedAnalytics, error) {
	out := api.ParkedAnalytics{Tz: q.Loc.String(), Bucket: api.ParkedAnalyticsBucket(q.Bucket), CostBasis: basis,
		Buckets: []api.ParkedAnalyticsPeriod{}}
	var first *time.Time
	if len(spots) > 0 {
		first = &spots[0].start
	}
	buckets, err := bucketSpan(q, first, now)
	if err != nil {
		return out, err
	}
	accs := make([]parkedAcc, len(buckets))
	index := bucketIndex(buckets)
	var total parkedAcc
	for _, p := range spots {
		total.add(p)
		if i, ok := index[bucketStart(p.start, q.Loc, q.Bucket, q.WeekStart)]; ok {
			accs[i].add(p)
		}
	}
	price := basis.PricePerKwh
	for i, b := range buckets {
		a := &accs[i]
		km, kwh, cost := a.figures(eff, price)
		out.Buckets = append(out.Buckets, api.ParkedAnalyticsPeriod{
			Date: bucketDate(b), Parks: a.parks, DurationMin: a.min, MeasuredParks: a.measured,
			RangeLostKm: km, EnergyLostKwh: kwh, Cost: cost,
		})
	}
	km, kwh, cost := total.figures(eff, price)
	out.Totals = api.ParkedAnalyticsTotals{Parks: total.parks, DurationMin: total.min, MeasuredParks: total.measured,
		RangeLostKm: km, EnergyLostKwh: kwh, Cost: cost}
	return out, nil
}

// ParkedMap returns where the car was parked, newest first, one row per parked period.
func (s *Store) ParkedMap(ctx context.Context, carID int32, r Range, limit int, at []string) (api.ParkedMap, error) {
	out := api.ParkedMap{Parks: []api.ParkedSpot{}}
	spots, eff, err := s.parkedSpots(ctx, carID, r, limit+1, at)
	if err != nil {
		return out, err
	}
	if len(spots) > limit {
		spots, out.Truncated = spots[:limit], true
	}
	for _, p := range spots {
		x := api.ParkedSpot{
			DriveId: p.driveID, StartDate: p.start, DurationMin: p.minutes(), Charged: p.charged,
			Place: &api.Place{Label: p.place, GeofenceId: intp(p.geo), AddressId: intp(p.addr)},
			Lat:   p.lat, Lng: p.lng,
		}
		if !p.open {
			x.EndDate = ptr(p.end)
		}
		if p.lostKm != nil {
			x.RangeLostKm = ptr(round1(*p.lostKm))
			if eff != nil {
				x.EnergyLostKwh = ptr(round2(*p.lostKm * *eff))
			}
		}
		out.Parks = append(out.Parks, x)
	}
	return out, nil
}
