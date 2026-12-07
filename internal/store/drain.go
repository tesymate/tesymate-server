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

// Parked drain: range lost between two drives without a charge in between.
const (
	minParkedHours = 1.0 // shorter stops are within the rounding of the range readings
	worstMinHours  = 6.0 // a "worst period" must be long enough for its rate to mean something
	topPlaces      = 5
	topWorst       = 5
	// The awake/asleep fit needs a day of each before it can tell them apart.
	minFitHours = 24.0
)

type parkedPeriod struct {
	driveID    int64
	start, end time.Time
	place      *string
	lostKm     float64
	awakeHours float64
}

func (p parkedPeriod) hours() float64 { return p.end.Sub(p.start).Hours() }

type interval struct{ start, end time.Time }

func (s *Store) ParkedDrain(ctx context.Context, carID int32, r Range, tz string) (api.ParkedDrain, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return api.ParkedDrain{}, err
	}
	var eff *float64
	if err := s.db.QueryRow(ctx, `SELECT efficiency::float8 FROM public.cars WHERE id = $1`, carID).Scan(&eff); err != nil {
		if err == pgx.ErrNoRows {
			return api.ParkedDrain{}, ErrNotFound
		}
		return api.ParkedDrain{}, err
	}

	rows, err := s.db.Query(ctx, `
		WITH dr AS (
			SELECT d.id, d.car_id, d.end_date, d.end_rated_range_km::float8 AS r0,
			       d.end_geofence_id, d.end_address_id,
			       lead(d.start_date) OVER w AS next_start,
			       lead(d.start_rated_range_km::float8) OVER w AS r1
			FROM public.drives d
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL
			WINDOW w AS (ORDER BY d.start_date, d.id)
		)
		SELECT dr.id, dr.end_date, dr.next_start, `+placeLabel("g", "a")+`, dr.r0 - dr.r1
		FROM dr
		LEFT JOIN public.addresses a ON a.id = dr.end_address_id
		LEFT JOIN public.geofences g ON g.id = dr.end_geofence_id
		WHERE dr.next_start IS NOT NULL AND dr.r0 IS NOT NULL AND dr.r1 IS NOT NULL
		  AND dr.end_date >= $2 AND dr.end_date < $3
		  AND dr.next_start - dr.end_date >= make_interval(secs => $4 * 3600)
		  AND NOT EXISTS (
			SELECT 1 FROM public.charging_processes cp
			WHERE cp.car_id = dr.car_id AND cp.start_date >= dr.end_date AND cp.start_date < dr.next_start)
		ORDER BY dr.end_date`, carID, r.From, r.To, minParkedHours)
	if err != nil {
		return api.ParkedDrain{}, err
	}
	periods, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parkedPeriod, error) {
		var p parkedPeriod
		err := row.Scan(&p.driveID, &p.start, &p.end, &p.place, &p.lostKm)
		p.start, p.end = p.start.UTC(), p.end.UTC()
		return p, err
	})
	if err != nil {
		return api.ParkedDrain{}, err
	}

	var online []interval
	if len(periods) > 0 {
		// Overlap is computed in Go: a correlated subquery per period takes seconds.
		rows, err := s.db.Query(ctx, `
			SELECT start_date, coalesce(end_date, now()) FROM public.states
			WHERE car_id = $1 AND state = 'online' AND start_date < $3 AND coalesce(end_date, now()) > $2
			ORDER BY start_date`, carID, periods[0].start, periods[len(periods)-1].end)
		if err != nil {
			return api.ParkedDrain{}, err
		}
		online, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (interval, error) {
			var i interval
			err := row.Scan(&i.start, &i.end)
			return i, err
		})
		if err != nil {
			return api.ParkedDrain{}, err
		}
	}
	addAwake(periods, online)
	return parkedDrain(periods, eff, loc), nil
}

// addAwake sets each period's awake hours from the online intervals. Both lists are sorted by
// start and periods do not overlap each other.
func addAwake(periods []parkedPeriod, online []interval) {
	j := 0
	for i := range periods {
		p := &periods[i]
		for j < len(online) && !online[j].end.After(p.start) {
			j++
		}
		for k := j; k < len(online) && online[k].start.Before(p.end); k++ {
			from := maxTime(online[k].start, p.start)
			to := minTime(online[k].end, p.end)
			if to.After(from) {
				p.awakeHours += to.Sub(from).Hours()
			}
		}
	}
}

func parkedDrain(periods []parkedPeriod, eff *float64, loc *time.Location) api.ParkedDrain {
	out := api.ParkedDrain{
		ByPlace: []api.ParkedDrainGroup{}, Monthly: []api.ParkedDrainGroup{}, Worst: []api.ParkedDrainPeriod{},
	}
	total := drainGroup{}
	places := map[string]*drainGroup{}
	var placeOrder []string
	unknown := &drainGroup{}
	months := map[string]*drainGroup{}
	var monthOrder []string
	// Least-squares sums for lost = a·awake + b·asleep.
	var saa, sbb, sab, sya, syb float64

	for _, p := range periods {
		total.add(p)
		if p.place != nil {
			g, ok := places[*p.place]
			if !ok {
				g = &drainGroup{}
				places[*p.place] = g
				placeOrder = append(placeOrder, *p.place)
			}
			g.add(p)
		} else {
			unknown.add(p)
		}
		m := p.start.In(loc).Format("2006-01")
		g, ok := months[m]
		if !ok {
			g = &drainGroup{}
			months[m] = g
			monthOrder = append(monthOrder, m)
		}
		g.add(p)

		a, b := p.awakeHours, p.hours()-p.awakeHours
		saa, sbb, sab, sya, syb = saa+a*a, sbb+b*b, sab+a*b, sya+p.lostKm*a, syb+p.lostKm*b
	}

	out.Periods = total.periods
	out.Hours = math.Round(total.hours)
	out.RangeLostKm = round1(total.lostKm)
	out.KmPerDay, out.AwakePercent = total.kmPerDay(), total.awakePercent()
	out.KwhPerDay = total.kwhPerDay(eff)
	if eff != nil && *eff > 0 {
		out.EnergyLostKwh = ptr(round1(total.lostKm * *eff))
	}

	if det := saa*sbb - sab*sab; total.awakeHours >= minFitHours && total.hours-total.awakeHours >= minFitHours && det > 0 {
		a := (sbb*sya - sab*syb) / det
		b := (saa*syb - sab*sya) / det
		// A negative rate or awake cheaper than asleep means noise, not a finding.
		if b >= 0 && a > b {
			out.KmPerAwakeHour, out.KmPerAsleepHour = ptr(round2(a)), ptr(round2(b))
		}
	}

	slices.SortStableFunc(placeOrder, func(x, y string) int { return cmp.Compare(places[y].hours, places[x].hours) })
	for i, name := range placeOrder {
		if i < topPlaces {
			out.ByPlace = append(out.ByPlace, places[name].api(ptr(name), eff))
		} else {
			unknown.merge(places[name])
		}
	}
	if unknown.periods > 0 {
		out.ByPlace = append(out.ByPlace, unknown.api(nil, eff))
	}
	for _, m := range monthOrder {
		out.Monthly = append(out.Monthly, months[m].api(ptr(m), eff))
	}

	var long []parkedPeriod
	for _, p := range periods {
		if p.hours() >= worstMinHours {
			long = append(long, p)
		}
	}
	slices.SortStableFunc(long, func(x, y parkedPeriod) int { return cmp.Compare(y.lostKm/y.hours(), x.lostKm/x.hours()) })
	for _, p := range long[:min(topWorst, len(long))] {
		g := drainGroup{}
		g.add(p)
		out.Worst = append(out.Worst, api.ParkedDrainPeriod{
			DriveId: p.driveID, StartDate: p.start, EndDate: p.end, Place: p.place,
			Hours: round1(p.hours()), RangeLostKm: round1(p.lostKm),
			KmPerDay: g.kmPerDay(), AwakePercent: g.awakePercent(),
		})
	}
	return out
}

type drainGroup struct {
	periods                   int
	hours, awakeHours, lostKm float64
}

func (g *drainGroup) add(p parkedPeriod) {
	g.periods++
	g.hours += p.hours()
	g.awakeHours += p.awakeHours
	g.lostKm += p.lostKm
}

func (g *drainGroup) merge(o *drainGroup) {
	g.periods += o.periods
	g.hours += o.hours
	g.awakeHours += o.awakeHours
	g.lostKm += o.lostKm
}

func (g *drainGroup) kmPerDay() *float64 {
	if g.hours <= 0 {
		return nil
	}
	return ptr(round1(g.lostKm / g.hours * 24))
}

func (g *drainGroup) kwhPerDay(eff *float64) *float64 {
	if g.hours <= 0 || eff == nil || *eff <= 0 {
		return nil
	}
	return ptr(round2(g.lostKm * *eff / g.hours * 24))
}

func (g *drainGroup) awakePercent() *float64 {
	if g.hours <= 0 {
		return nil
	}
	return ptr(round1(g.awakeHours / g.hours * 100))
}

func (g *drainGroup) api(key *string, eff *float64) api.ParkedDrainGroup {
	return api.ParkedDrainGroup{
		Key: key, Periods: g.periods, Hours: math.Round(g.hours), RangeLostKm: round1(g.lostKm),
		KmPerDay: g.kmPerDay(), KwhPerDay: g.kwhPerDay(eff), AwakePercent: g.awakePercent(),
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
