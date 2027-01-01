package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// maxFilterPlaces bounds each list of a PlaceFilter; nobody picks more places by hand.
const maxFilterPlaces = 100

// PlaceFilter keeps drives that started at any of Start and ended at any of End; an empty side
// matches every drive. Places are the labels the drive lists show (the name of a saved place, or
// the address), so nearby addresses with the same label count as one place, like in Places.
// Both also keeps the drives of the opposite direction, from any of End to any of Start.
//
// At is the filter for what happens in one place: charges and parked periods at any of these.
type PlaceFilter struct {
	Start, End []string
	Both       bool
	At         []string
}

// Active reports whether the filter is about drives.
func (f PlaceFilter) Active() bool { return len(f.Start) > 0 || len(f.End) > 0 }

// ParsePlaceFilter reads the repeatable `start_place` and `end_place` query parameters and
// `both_directions`.
func ParsePlaceFilter(start, end *[]string, both *bool) (PlaceFilter, error) {
	f := PlaceFilter{Both: both != nil && *both}
	for _, side := range []struct {
		name string
		in   *[]string
		out  *[]string
	}{{"start_place", start, &f.Start}, {"end_place", end, &f.End}} {
		var err error
		if *side.out, err = parsePlaces(side.name, side.in); err != nil {
			return f, err
		}
	}
	return f, nil
}

// ParseStopPlaces reads the repeatable `place` query parameter, the At of a PlaceFilter.
func ParseStopPlaces(in *[]string) ([]string, error) { return parsePlaces("place", in) }

func parsePlaces(name string, in *[]string) ([]string, error) {
	if in == nil {
		return nil, nil
	}
	var out []string
	for _, label := range *in {
		if label != "" && !slices.Contains(out, label) {
			out = append(out, label)
		}
	}
	if len(out) > maxFilterPlaces {
		return nil, invalid("at most %d values for %s", maxFilterPlaces, name)
	}
	return out, nil
}

// args returns the parameters for placeFilterSQL: NULL for a side without a filter.
func (f PlaceFilter) args() (start, end any, both bool) {
	return placesArg(f.Start), placesArg(f.End), f.Both
}

// placesArg is the parameter for atPlaceSQL: NULL without places.
func placesArg(labels []string) any {
	if len(labels) == 0 {
		return nil
	}
	return labels
}

// atPlaceSQL is a condition on a row's place, given as its geofence and address id columns: any of
// the labels in the text[] parameter arg, or any place when that is NULL. The labels are turned
// into ids once per query, so no join per row is needed.
func atPlaceSQL(geofenceID, addressID string, arg int) string {
	return fmt.Sprintf(`($%[3]d::text[] IS NULL
			OR %[1]s IN (SELECT fg.id FROM public.geofences fg WHERE fg.name = ANY($%[3]d::text[]))
			OR (%[1]s IS NULL AND %[2]s IN (
				SELECT fa.id FROM public.addresses fa WHERE `+addressLabel("fa")+` = ANY($%[3]d::text[]))))`, geofenceID, addressID, arg)
}

// placeFilterSQL is a condition on the drive row with this alias. startArg and endArg are the
// positions of the filter's text[] parameters, bothArg that of its boolean.
func placeFilterSQL(drive string, startArg, endArg, bothArg int) string {
	side := func(which string, arg int) string {
		return atPlaceSQL(drive+"."+which+"_geofence_id", drive+"."+which+"_address_id", arg)
	}
	return fmt.Sprintf("((%s AND %s) OR ($%d::boolean AND %s AND %s))",
		side("start", startArg), side("end", endArg), bothArg, side("start", endArg), side("end", startArg))
}

// DrivePlaces counts the finished drives of the range by start and end place, most driven first.
// The pairs let a client narrow one side by the other without asking again.
func (s *Store) DrivePlaces(ctx context.Context, carID int32, r Range, f TagFilter) (api.DrivePlaces, error) {
	out := api.DrivePlaces{Routes: []api.DrivePlacePair{}}
	tags, untagged := f.args()
	rows, err := s.db.Query(ctx, `
		SELECT `+placeLabel("sg", "sa")+` AS start_place, `+placeLabel("eg", "ea")+` AS end_place, count(*)::int AS drives
		FROM public.drives d
		LEFT JOIN public.addresses sa ON sa.id = d.start_address_id
		LEFT JOIN public.addresses ea ON ea.id = d.end_address_id
		LEFT JOIN public.geofences sg ON sg.id = d.start_geofence_id
		LEFT JOIN public.geofences eg ON eg.id = d.end_geofence_id
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
		  AND `+tagFilterSQL("'drive'", "d.id", 4, 5)+`
		GROUP BY 1, 2
		ORDER BY drives DESC, start_place, end_place`, carID, r.From, r.To, tags, untagged)
	if err != nil {
		return out, err
	}
	out.Routes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.DrivePlacePair, error) {
		var p api.DrivePlacePair
		err := row.Scan(&p.Start, &p.End, &p.Drives)
		return p, err
	})
	return out, err
}

// ChargePlaces counts the finished charges of the range by place, most used first. Charges
// without a known place are left out: there is nothing to choose them by.
func (s *Store) ChargePlaces(ctx context.Context, carID int32, r Range, charger string, f TagFilter) (api.StopPlaces, error) {
	tags, untagged := f.args()
	return s.stopPlaces(ctx, `
		SELECT `+placeLabel("g", "a")+` AS label
		FROM public.charging_processes cp
		LEFT JOIN public.addresses a ON a.id = cp.address_id
		LEFT JOIN public.geofences g ON g.id = cp.geofence_id
		WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
		  AND `+tagFilterSQL("'charge'", "cp.id", 4, 5)+`
		  AND ($6 = '' OR `+chargeDCSQL+` = ($6 = 'dc'))`, carID, r.From, r.To, tags, untagged, charger)
}

// ParkedPlaces is ChargePlaces for the parked periods that started in the range. A parked period
// is where the drive before it ended.
func (s *Store) ParkedPlaces(ctx context.Context, carID int32, r Range) (api.StopPlaces, error) {
	return s.stopPlaces(ctx, `
		SELECT `+placeLabel("g", "a")+` AS label
		FROM public.drives d
		LEFT JOIN public.addresses a ON a.id = d.end_address_id
		LEFT JOIN public.geofences g ON g.id = d.end_geofence_id
		WHERE d.car_id = $1 AND d.end_date >= $2 AND d.end_date < $3`, carID, r.From, r.To)
}

// stopPlaces counts the rows of a query with one label column.
func (s *Store) stopPlaces(ctx context.Context, labels string, args ...any) (api.StopPlaces, error) {
	out := api.StopPlaces{Places: []api.StopPlaceCount{}}
	rows, err := s.db.Query(ctx, `
		SELECT label, count(*)::int AS stops FROM (`+labels+`) x
		WHERE label IS NOT NULL GROUP BY label ORDER BY stops DESC, label`, args...)
	if err != nil {
		return out, err
	}
	out.Places, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.StopPlaceCount, error) {
		var p api.StopPlaceCount
		err := row.Scan(&p.Label, &p.Count)
		return p, err
	})
	return out, err
}
