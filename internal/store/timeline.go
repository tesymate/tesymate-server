package store

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Timeline kinds, ordered by rank: at the same timestamp a drive sorts before the parked period
// that it ends and a charge sorts between them (newest first).
const (
	KindParked = "parked"
	KindCharge = "charge"
	KindDrive  = "drive"
)

var kindRank = map[string]int{KindParked: 0, KindCharge: 1, KindDrive: 2}

// TimelineCursor extends the keyset with the kind rank, because a parked period starts at
// exactly the end of a drive and may share its timestamp with other events.
type TimelineCursor struct {
	T    time.Time
	Rank int
	ID   int64
}

func (c TimelineCursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d:%d:%d", c.T.UnixMicro(), c.Rank, c.ID))
}

func DecodeTimelineCursor(s *string) (*TimelineCursor, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(*s)
	if err != nil {
		return nil, ErrBadCursor
	}
	parts := strings.Split(string(b), ":")
	if len(parts) != 3 {
		return nil, ErrBadCursor
	}
	us, err1 := strconv.ParseInt(parts[0], 10, 64)
	rank, err2 := strconv.Atoi(parts[1])
	id, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, ErrBadCursor
	}
	return &TimelineCursor{T: time.UnixMicro(us).UTC(), Rank: rank, ID: id}, nil
}

// Charger kinds for the timeline's charge filter. A charge is DC when the car reported a fast
// charger in any of its samples, the same rule as the charge detail and charging stats.
const (
	ChargerAC = "ac"
	ChargerDC = "dc"
)

// Timeline lists drives, charges and the parked periods between drives, newest first.
// kinds filters the result; empty means all. charger ("ac", "dc" or "" for both) filters charges
// only. A tag filter leaves out parked periods, which cannot carry tags. A start or end place
// leaves only drives and a place (At) only charges and parked periods; with both, each kind keeps
// to its own filter.
func (s *Store) Timeline(ctx context.Context, carID int32, r Range, cur *TimelineCursor, limit int, kinds []string, charger string, f TagFilter, places PlaceFilter) (api.TimelinePage, error) {
	if len(kinds) == 0 {
		kinds = []string{KindDrive, KindCharge, KindParked}
	}
	if f.Active() {
		kinds = slices.DeleteFunc(slices.Clone(kinds), func(k string) bool { return k == KindParked })
	}
	if at := len(places.At) > 0; at || places.Active() {
		kinds = slices.DeleteFunc(slices.Clone(kinds), func(k string) bool {
			if k == KindDrive {
				return !places.Active()
			}
			return !at
		})
	}
	tags, untagged := f.args()
	startPlaces, endPlaces, bothWays := places.args()
	ct, crank, cid := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 99, int64(0)
	if cur != nil {
		ct, crank, cid = cur.T, cur.Rank, cur.ID
	}

	// Index of events. The tables are small (one row per drive or charge), so a scan of the car's
	// rows is cheap even without a start_date index.
	rows, err := s.db.Query(ctx, `
		WITH ev AS (
			SELECT 'drive' AS kind, 2 AS rank, d.id, d.start_date AS t FROM public.drives d
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND `+placeFilterSQL("d", 12, 13, 14)+`
			UNION ALL
			SELECT 'charge', 1, cp.id, cp.start_date FROM public.charging_processes cp
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL
			  AND ($11 = '' OR coalesce((SELECT bool_or(c.fast_charger_present) FROM public.charges c
			                             WHERE c.charging_process_id = cp.id), false) = ($11 = 'dc'))
			  AND `+atPlaceSQL("cp.geofence_id", "cp.address_id", 15)+`
			UNION ALL
			SELECT 'parked', 0, id, end_date FROM public.drives
			WHERE car_id = $1 AND end_date IS NOT NULL
			  AND `+atPlaceSQL("end_geofence_id", "end_address_id", 15)+`
		)
		SELECT kind, rank, id, t FROM ev
		WHERE kind = ANY($2) AND t >= $3 AND t < $4 AND (t, rank, id) < ($5, $6, $7)
		  AND `+tagFilterSQL("ev.kind", "ev.id", 9, 10)+`
		ORDER BY t DESC, rank DESC, id DESC
		LIMIT $8`, carID, kinds, r.From, r.To, ct, crank, cid, limit+1, tags, untagged, charger, startPlaces, endPlaces, bothWays, placesArg(places.At))
	if err != nil {
		return api.TimelinePage{}, err
	}
	type ref struct {
		kind string
		rank int
		id   int64
		t    time.Time
	}
	refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ref, error) {
		var x ref
		err := row.Scan(&x.kind, &x.rank, &x.id, &x.t)
		x.t = x.t.UTC()
		return x, err
	})
	if err != nil {
		return api.TimelinePage{}, err
	}

	page := api.TimelinePage{Items: []api.TimelineItem{}}
	if len(refs) > limit {
		last := refs[limit-1]
		refs = refs[:limit]
		page.NextCursor = ptr(TimelineCursor{T: last.t, Rank: last.rank, ID: last.id}.Encode())
	}

	var driveIDs, chargeIDs, parkedIDs []int64
	for _, x := range refs {
		switch x.kind {
		case KindDrive:
			driveIDs = append(driveIDs, x.id)
		case KindCharge:
			chargeIDs = append(chargeIDs, x.id)
		case KindParked:
			parkedIDs = append(parkedIDs, x.id)
		}
	}
	drives, err := s.drivesByID(ctx, carID, driveIDs)
	if err != nil {
		return page, err
	}
	charges, err := s.chargesByID(ctx, carID, chargeIDs)
	if err != nil {
		return page, err
	}
	parked, err := s.parkedByDriveID(ctx, carID, parkedIDs)
	if err != nil {
		return page, err
	}

	for _, x := range refs {
		item := api.TimelineItem{Type: api.TimelineItemType(x.kind), StartDate: x.t}
		switch x.kind {
		case KindDrive:
			d, ok := drives[x.id]
			if !ok {
				continue
			}
			item.Drive, item.EndDate = &d, d.EndDate
		case KindCharge:
			c, ok := charges[x.id]
			if !ok {
				continue
			}
			item.Charge, item.EndDate = &c, c.EndDate
		case KindParked:
			p, ok := parked[x.id]
			if !ok {
				continue
			}
			item.Parked, item.EndDate = &p, p.EndDate
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func (s *Store) drivesByID(ctx context.Context, carID int32, ids []int64) (map[int64]api.Drive, error) {
	out := map[int64]api.Drive{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, driveSelect+` WHERE d.car_id = $1 AND d.id = ANY($2)`, carID, ids)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanDrive)
	if err == nil {
		err = s.annotateDrives(ctx, list)
	}
	for _, d := range list {
		out[d.Id] = d
	}
	return out, err
}

func (s *Store) chargesByID(ctx context.Context, carID int32, ids []int64) (map[int64]api.Charge, error) {
	out := map[int64]api.Charge{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, chargeSelect+` WHERE cp.car_id = $1 AND cp.id = ANY($2)`, carID, ids)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanCharge)
	cs := make([]api.Charge, len(list))
	for i, r := range list {
		cs[i] = r.Charge
	}
	if err == nil {
		err = s.annotateCharges(ctx, cs)
	}
	for _, c := range cs {
		out[c.Id] = c
	}
	return out, err
}

// parkedByDriveID builds the parked period that starts when each given drive ends and lasts until
// the next drive starts (open-ended for the current one). Range and battery lost are reported only
// when no charge happened in between; otherwise the difference would include charging.
func (s *Store) parkedByDriveID(ctx context.Context, carID int32, ids []int64) (map[int64]api.ParkedPeriod, error) {
	out := map[int64]api.ParkedPeriod{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT d.id, d.end_date, nd.start_date,
		       `+placeLabel("eg", "ea")+`, d.end_geofence_id, d.end_address_id,
		       ep.battery_level, nd.start_battery,
		       d.end_rated_range_km::float8, nd.start_rated_range_km::float8,
		       (SELECT count(*) FROM public.charging_processes cp
		        WHERE cp.car_id = d.car_id AND cp.start_date >= d.end_date
		          AND (nd.start_date IS NULL OR cp.start_date < nd.start_date))
		FROM public.drives d
		LEFT JOIN public.positions ep ON ep.id = d.end_position_id
		LEFT JOIN public.addresses ea ON ea.id = d.end_address_id
		LEFT JOIN public.geofences eg ON eg.id = d.end_geofence_id
		LEFT JOIN LATERAL (
			SELECT n.start_date, n.start_rated_range_km, sp.battery_level AS start_battery
			FROM public.drives n
			LEFT JOIN public.positions sp ON sp.id = n.start_position_id
			WHERE n.car_id = d.car_id AND n.start_date >= d.end_date AND n.id <> d.id
			ORDER BY n.start_date, n.id
			LIMIT 1
		) nd ON true
		WHERE d.car_id = $1 AND d.id = ANY($2)`, carID, ids)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.ParkedPeriod, error) {
		var p api.ParkedPeriod
		var sBat, eBat *int16
		var geo, addr *int32
		var charges int64
		p.Place = &api.Place{}
		err := row.Scan(&p.DriveId, &p.StartDate, &p.EndDate,
			&p.Place.Label, &geo, &addr,
			&sBat, &eBat, &p.StartRatedRangeKm, &p.EndRatedRangeKm, &charges)
		if err != nil {
			return p, err
		}
		p.StartDate = p.StartDate.UTC()
		if p.EndDate != nil {
			t := p.EndDate.UTC()
			p.EndDate = &t
			p.DurationMin = ptr(int(t.Sub(p.StartDate).Minutes()))
		}
		p.Place.GeofenceId, p.Place.AddressId = intp(geo), intp(addr)
		p.StartBatteryLevel, p.EndBatteryLevel = intp(sBat), intp(eBat)
		p.Charges = int(charges)
		if charges == 0 && p.StartRatedRangeKm != nil && p.EndRatedRangeKm != nil {
			p.RangeLostKm = ptr(max(0, *p.StartRatedRangeKm-*p.EndRatedRangeKm))
			if p.StartBatteryLevel != nil && p.EndBatteryLevel != nil {
				p.BatteryLost = ptr(max(0, *p.StartBatteryLevel-*p.EndBatteryLevel))
			}
		}
		return p, nil
	})
	for _, p := range list {
		out[p.DriveId] = p
	}
	return out, err
}

// ParseKinds validates a comma-separated kinds filter.
func ParseKinds(s *string) ([]string, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	var out []string
	for _, k := range strings.Split(*s, ",") {
		k = strings.TrimSpace(k)
		if _, ok := kindRank[k]; !ok {
			return nil, fmt.Errorf("unknown timeline type %q (use drive, charge, parked)", k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}
