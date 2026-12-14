package store

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

const (
	topChargePlaces = 5
	socStep         = 5
)

type chargeSession struct {
	start                time.Time
	added, used, cost    *float64
	durationMin          *int32
	startLevel, endLevel *int16
	place                *string
	fast                 bool
}

func (s *Store) ChargingStats(ctx context.Context, carID int32, r Range, tz string) (api.ChargingStats, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return api.ChargingStats{}, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT cp.start_date, cp.charge_energy_added::float8, cp.charge_energy_used::float8, cp.cost::float8,
		       cp.duration_min::int4, cp.start_battery_level, cp.end_battery_level,
		       `+placeLabel("g", "a")+`,
		       coalesce((SELECT bool_or(c.fast_charger_present) FROM public.charges c WHERE c.charging_process_id = cp.id), false)
		FROM public.charging_processes cp
		LEFT JOIN public.addresses a ON a.id = cp.address_id
		LEFT JOIN public.geofences g ON g.id = cp.geofence_id
		WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
		ORDER BY cp.start_date`, carID, r.From, r.To)
	if err != nil {
		return api.ChargingStats{}, err
	}
	sessions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (chargeSession, error) {
		var c chargeSession
		err := row.Scan(&c.start, &c.added, &c.used, &c.cost, &c.durationMin, &c.startLevel, &c.endLevel, &c.place, &c.fast)
		return c, err
	})
	if err != nil {
		return api.ChargingStats{}, err
	}
	out := chargingStats(sessions, loc)

	// Per-session average within each step first, then median and max across sessions.
	rows, err = s.db.Query(ctx, `
		WITH per AS (
			SELECT c.charging_process_id, (floor(c.battery_level / $4::float8) * $4)::int AS soc,
			       avg(c.charger_power)::float8 AS kw
			FROM public.charges c
			JOIN public.charging_processes cp ON cp.id = c.charging_process_id
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
			  AND c.fast_charger_present AND c.charger_power > 0 AND c.battery_level IS NOT NULL
			GROUP BY 1, 2
		)
		SELECT soc, count(*)::int, percentile_cont(0.5) WITHIN GROUP (ORDER BY kw), max(kw)
		FROM per GROUP BY soc ORDER BY soc`, carID, r.From, r.To, socStep)
	if err != nil {
		return out, err
	}
	out.DcCurve, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.DcCurvePoint, error) {
		var p api.DcCurvePoint
		err := row.Scan(&p.Soc, &p.Sessions, &p.TypicalKw, &p.BestKw)
		p.TypicalKw, p.BestKw = math.Round(p.TypicalKw), math.Round(p.BestKw)
		return p, err
	})
	return out, err
}

// chargingStats aggregates sessions (oldest first); the DC curve is filled by the caller.
func chargingStats(sessions []chargeSession, loc *time.Location) api.ChargingStats {
	var all, ac, dc typeAgg
	places := map[string]*api.ChargingPlace{}
	var placeOrder []string
	other := &api.ChargingPlace{}
	months := map[string]*api.ChargingMonth{}
	var monthOrder []string

	for _, c := range sessions {
		all.add(c)
		if c.fast {
			dc.add(c)
		} else {
			ac.add(c)
		}

		p := other
		if c.place != nil {
			var ok bool
			if p, ok = places[*c.place]; !ok {
				p = &api.ChargingPlace{Key: c.place}
				places[*c.place] = p
				placeOrder = append(placeOrder, *c.place)
			}
		}
		addPlace(p, c)

		m := c.start.In(loc).Format("2006-01")
		mo, ok := months[m]
		if !ok {
			mo = &api.ChargingMonth{Month: m}
			months[m] = mo
			monthOrder = append(monthOrder, m)
		}
		mo.Sessions++
		if c.added != nil {
			if c.fast {
				mo.DcKwh += *c.added
			} else {
				mo.AcKwh += *c.added
			}
		}
		if c.cost != nil {
			mo.Cost = ptr(deref(mo.Cost) + *c.cost)
		}
	}

	out := api.ChargingStats{
		All: all.api(all.added), Ac: ac.api(all.added), Dc: dc.api(all.added),
		ByPlace: []api.ChargingPlace{}, Monthly: []api.ChargingMonth{}, DcCurve: []api.DcCurvePoint{},
	}
	slices.SortStableFunc(placeOrder, func(x, y string) int {
		return cmp.Compare(places[y].EnergyAddedKwh, places[x].EnergyAddedKwh)
	})
	for i, name := range placeOrder {
		if i < topChargePlaces {
			out.ByPlace = append(out.ByPlace, roundPlace(*places[name]))
		} else {
			mergePlace(other, places[name])
		}
	}
	if other.Sessions > 0 {
		out.ByPlace = append(out.ByPlace, roundPlace(*other))
	}
	for _, m := range monthOrder {
		mo := *months[m]
		mo.AcKwh, mo.DcKwh = round1(mo.AcKwh), round1(mo.DcKwh)
		if mo.Cost != nil {
			mo.Cost = ptr(round2(*mo.Cost))
		}
		out.Monthly = append(out.Monthly, mo)
	}
	return out
}

type typeAgg struct {
	sessions, costed, levelN int
	added, minutes           float64
	effAdded, effUsed        float64
	cost, costedAdded        float64
	startSum, endSum         float64
}

func (t *typeAgg) add(c chargeSession) {
	t.sessions++
	added := deref(c.added)
	t.added += added
	if c.durationMin != nil {
		t.minutes += float64(*c.durationMin)
	}
	if c.added != nil && c.used != nil && *c.used > 0 {
		t.effAdded += added
		t.effUsed += *c.used
	}
	if c.cost != nil {
		t.costed++
		t.cost += *c.cost
		t.costedAdded += added
	}
	if c.startLevel != nil && c.endLevel != nil {
		t.levelN++
		t.startSum += float64(*c.startLevel)
		t.endSum += float64(*c.endLevel)
	}
}

func (t *typeAgg) api(totalAdded float64) api.ChargingTypeStats {
	out := api.ChargingTypeStats{
		Sessions: t.sessions, EnergyAddedKwh: round1(t.added), DurationMin: int(t.minutes), CostedSessions: t.costed,
	}
	if totalAdded > 0 {
		out.EnergySharePercent = ptr(round1(t.added / totalAdded * 100))
	}
	if t.minutes > 0 {
		out.AvgPowerKw = ptr(round1(t.added / t.minutes * 60))
	}
	if t.effUsed > 0 {
		out.EfficiencyPercent = ptr(round1(min(1, t.effAdded/t.effUsed) * 100))
	}
	if t.costed > 0 {
		out.Cost = ptr(round2(t.cost))
		if t.costedAdded > 0 {
			out.CostPerKwh = ptr(round2(t.cost / t.costedAdded))
		}
	}
	if t.levelN > 0 {
		out.AvgStartLevel = ptr(math.Round(t.startSum / float64(t.levelN)))
		out.AvgEndLevel = ptr(math.Round(t.endSum / float64(t.levelN)))
	}
	return out
}

func addPlace(p *api.ChargingPlace, c chargeSession) {
	p.Sessions++
	if c.fast {
		p.DcSessions++
	}
	p.EnergyAddedKwh += deref(c.added)
	if c.cost != nil {
		p.Cost = ptr(deref(p.Cost) + *c.cost)
	}
}

func mergePlace(dst, src *api.ChargingPlace) {
	dst.Sessions += src.Sessions
	dst.DcSessions += src.DcSessions
	dst.EnergyAddedKwh += src.EnergyAddedKwh
	if src.Cost != nil {
		dst.Cost = ptr(deref(dst.Cost) + *src.Cost)
	}
}

func roundPlace(p api.ChargingPlace) api.ChargingPlace {
	p.EnergyAddedKwh = round1(p.EnergyAddedKwh)
	if p.Cost != nil {
		p.Cost = ptr(round2(*p.Cost))
	}
	return p
}

func deref(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}
