package store

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// analyticsCharge is the per-charge input of the charge aggregation. Start is UTC.
type analyticsCharge struct {
	Start   time.Time
	DC      bool
	Added   float64
	Used    *float64
	RangeKm float64
	Min     int
	Cost    *float64
}

// chargeDCSQL is true when the car reported a fast charger in any sample of the charge, the rule
// the charge detail, charging stats and the timeline's charger filter use.
const chargeDCSQL = `coalesce((SELECT bool_or(c.fast_charger_present) FROM public.charges c
	WHERE c.charging_process_id = cp.id), false)`

// ChargeAnalytics loads the matching charges in one query on public.charging_processes (a few
// hundred rows a year) and aggregates them in Go per bucket. public.positions is never read.
func (s *Store) ChargeAnalytics(ctx context.Context, carID int32, q AnalyticsQuery, now time.Time) (api.ChargeAnalytics, error) {
	r, err := OpenRange(q.From, q.To)
	if err != nil {
		return api.ChargeAnalytics{}, err
	}
	tags, untagged := q.Tags.args()
	rows, err := s.db.Query(ctx, `
		SELECT start_date, dc, added, used, range_km, minutes, cost FROM (
			SELECT cp.start_date, `+chargeDCSQL+` AS dc,
			       COALESCE(cp.charge_energy_added, 0)::float8 AS added,
			       NULLIF(cp.charge_energy_used, 0)::float8 AS used,
			       GREATEST(COALESCE(cp.end_rated_range_km - cp.start_rated_range_km, 0), 0)::float8 AS range_km,
			       COALESCE(cp.duration_min, 0)::int AS minutes, cp.cost::float8 AS cost
			FROM public.charging_processes cp
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
			  AND `+tagFilterSQL("'charge'", "cp.id", 4, 5)+` AND `+atPlaceSQL("cp.geofence_id", "cp.address_id", 7)+`
		) x
		WHERE $6 = '' OR dc = ($6 = 'dc')
		ORDER BY start_date`, carID, r.From, r.To, tags, untagged, q.Charger, placesArg(q.Places.At))
	if err != nil {
		return api.ChargeAnalytics{}, err
	}
	charges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (analyticsCharge, error) {
		var c analyticsCharge
		err := row.Scan(&c.Start, &c.DC, &c.Added, &c.Used, &c.RangeKm, &c.Min, &c.Cost)
		c.Start = c.Start.UTC()
		return c, err
	})
	if err != nil {
		return api.ChargeAnalytics{}, err
	}
	return aggregateCharges(charges, q, now)
}

// chargeAcc sums charges for a bucket or the totals.
type chargeAcc struct {
	charges, dcCharges int
	added, dcAdded     float64
	used, usedAdded    float64 // energy used, and the energy added of the same charges
	hasUsed            bool
	rangeKm            float64
	min                int
	cost, costAdded    float64
	costed             int
}

func (a *chargeAcc) add(c analyticsCharge) {
	a.charges++
	a.added += c.Added
	a.rangeKm += c.RangeKm
	a.min += c.Min
	if c.DC {
		a.dcCharges++
		a.dcAdded += c.Added
	}
	if c.Used != nil {
		a.used += *c.Used
		a.usedAdded += c.Added
		a.hasUsed = true
	}
	if c.Cost != nil {
		a.cost += *c.Cost
		a.costAdded += c.Added
		a.costed++
	}
}

// figures returns the shared fields of a bucket and the totals.
func (a *chargeAcc) figures() (used, eff, cost, perKwh *float64) {
	if a.hasUsed {
		used = ptr(round2(a.used))
		if a.used > 0 {
			// Measurement noise can put added above used; efficiency never exceeds 100 %.
			eff = ptr(math.Round(math.Min(a.usedAdded/a.used, 1)*10000) / 10000)
		}
	}
	if a.costed > 0 {
		cost = ptr(round2(a.cost))
		if a.costAdded > 0 {
			perKwh = ptr(math.Round(a.cost/a.costAdded*10000) / 10000)
		}
	}
	return used, eff, cost, perKwh
}

// aggregateCharges turns the charges (sorted by start) into the response. It is separate from
// the query so it can be tested without a database.
func aggregateCharges(charges []analyticsCharge, q AnalyticsQuery, now time.Time) (api.ChargeAnalytics, error) {
	out := api.ChargeAnalytics{Tz: q.Loc.String(), Bucket: api.ChargeAnalyticsBucket(q.Bucket), Buckets: []api.ChargeAnalyticsPeriod{}}
	var first *time.Time
	if len(charges) > 0 {
		first = &charges[0].Start
	}
	buckets, err := bucketSpan(q, first, now)
	if err != nil {
		return out, err
	}
	accs := make([]chargeAcc, len(buckets))
	index := bucketIndex(buckets)
	var total chargeAcc
	for _, c := range charges {
		total.add(c)
		if i, ok := index[bucketStart(c.Start, q.Loc, q.Bucket, q.WeekStart)]; ok {
			accs[i].add(c)
		}
	}
	for i, b := range buckets {
		a := &accs[i]
		used, eff, cost, perKwh := a.figures()
		out.Buckets = append(out.Buckets, api.ChargeAnalyticsPeriod{
			Date: bucketDate(b), Charges: a.charges, DcCharges: a.dcCharges,
			EnergyAddedKwh: round2(a.added), DcEnergyAddedKwh: round2(a.dcAdded), EnergyUsedKwh: used,
			RangeAddedKm: round1(a.rangeKm), DurationMin: a.min, Efficiency: eff,
			Cost: cost, CostPerKwh: perKwh, CostedCharges: a.costed,
		})
	}
	used, eff, cost, perKwh := total.figures()
	out.Totals = api.ChargeAnalyticsTotals{
		Charges: total.charges, DcCharges: total.dcCharges,
		EnergyAddedKwh: round2(total.added), DcEnergyAddedKwh: round2(total.dcAdded), EnergyUsedKwh: used,
		RangeAddedKm: round1(total.rangeKm), DurationMin: total.min, Efficiency: eff,
		Cost: cost, CostPerKwh: perKwh, CostedCharges: total.costed,
	}
	return out, nil
}

// ChargeMap returns where the matching charges happened, newest first, one row per charge.
func (s *Store) ChargeMap(ctx context.Context, carID int32, r Range, limit int, charger string, f TagFilter, at []string) (api.ChargeMap, error) {
	out := api.ChargeMap{Charges: []api.ChargeSpot{}}
	tags, untagged := f.args()
	rows, err := s.db.Query(ctx, `
		SELECT * FROM (
			SELECT cp.id, cp.start_date, `+placeLabel("g", "a")+`, cp.geofence_id, cp.address_id,
			       p.latitude::float8, p.longitude::float8, `+chargeDCSQL+` AS dc,
			       cp.charge_energy_added::float8, cp.duration_min::int, cp.cost::float8
			FROM public.charging_processes cp
			LEFT JOIN public.positions p ON p.id = cp.position_id
			LEFT JOIN public.addresses a ON a.id = cp.address_id
			LEFT JOIN public.geofences g ON g.id = cp.geofence_id
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
			  AND `+tagFilterSQL("'charge'", "cp.id", 5, 6)+` AND `+atPlaceSQL("cp.geofence_id", "cp.address_id", 8)+`
		) x
		WHERE $7 = '' OR dc = ($7 = 'dc')
		ORDER BY start_date DESC, id DESC
		LIMIT $4`, carID, r.From, r.To, limit+1, tags, untagged, charger, placesArg(at))
	if err != nil {
		return out, err
	}
	out.Charges, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.ChargeSpot, error) {
		var c api.ChargeSpot
		var geo, addr *int32
		c.Place = &api.Place{}
		err := row.Scan(&c.Id, &c.StartDate, &c.Place.Label, &geo, &addr, &c.Lat, &c.Lng, &c.Dc,
			&c.EnergyAddedKwh, &c.DurationMin, &c.Cost)
		c.Place.GeofenceId, c.Place.AddressId = intp(geo), intp(addr)
		if c.EnergyAddedKwh != nil {
			c.EnergyAddedKwh = ptr(round2(*c.EnergyAddedKwh))
		}
		return c, err
	})
	if err != nil {
		return out, err
	}
	if len(out.Charges) > limit {
		out.Charges, out.Truncated = out.Charges[:limit], true
	}
	return out, nil
}
