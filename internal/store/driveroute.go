package store

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

const (
	routeChunk       = 100  // drives per positions query
	routeToleranceM  = 50.0 // Douglas–Peucker tolerance
	routeMaxPoints   = 400  // per drive, after simplification
	routeFillBudget  = 12 * time.Second
	defaultMapLimit  = 5000
	earthRadiusM     = 6371008.8
	polylinePrecFact = 1e5
)

// FillDriveRoutes simplifies the routes of finished drives in the range that have no entry in
// tesymate.drive_route yet, newest first. With a budget it stops after the chunk that crosses it,
// so a request never runs into the server's write timeout; the rest is done on a later call or
// by the startup fill. Concurrent fills may simplify the same drive twice, which is harmless.
func (s *Store) FillDriveRoutes(ctx context.Context, carID *int32, r Range, budget time.Duration) (int, error) {
	start := time.Now()
	total := 0
	for budget <= 0 || time.Since(start) < budget {
		rows, err := s.db.Query(ctx, `
			SELECT d.id FROM public.drives d
			LEFT JOIN tesymate.drive_route x ON x.drive_id = d.id
			WHERE d.end_date IS NOT NULL AND x.drive_id IS NULL AND ($1::int IS NULL OR d.car_id = $1)
			  AND d.start_date >= $2 AND d.start_date < $3
			ORDER BY d.start_date DESC LIMIT $4`, carID, r.From, r.To, routeChunk)
		if err != nil {
			return total, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil || len(ids) == 0 {
			return total, err
		}
		if err := s.simplifyDrives(ctx, ids); err != nil {
			return total, err
		}
		total += len(ids)
	}
	return total, nil
}

func (s *Store) simplifyDrives(ctx context.Context, ids []int32) error {
	rows, err := s.db.Query(ctx, `
		SELECT drive_id, latitude::float8, longitude::float8 FROM public.positions
		WHERE drive_id = ANY($1) AND latitude IS NOT NULL AND longitude IS NOT NULL
		ORDER BY drive_id, date`, ids)
	if err != nil {
		return err
	}
	paths := make(map[int32][]latLng, len(ids))
	var id int32
	var p latLng
	if _, err := pgx.ForEachRow(rows, []any{&id, &p.lat, &p.lng}, func() error {
		paths[id] = append(paths[id], p)
		return nil
	}); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for _, id := range ids { // drives without positions still get a row, so they are not retried
		pts := simplifyRoute(paths[id], routeToleranceM, routeMaxPoints)
		batch.Queue(`
			INSERT INTO tesymate.drive_route (drive_id, car_id, start_date, points, polyline)
			SELECT id, car_id, start_date, $2, $3 FROM public.drives WHERE id = $1
			ON CONFLICT (drive_id) DO NOTHING`, id, len(pts), encodePolyline(pts))
	}
	return s.db.SendBatch(ctx, batch).Close()
}

// DriveMap returns the cached routes of the matching drives, newest first. Missing routes in the
// range are simplified first, within a time budget; drives still missing are counted as pending.
func (s *Store) DriveMap(ctx context.Context, carID int32, r Range, limit int, f TagFilter, places PlaceFilter) (api.DriveMap, error) {
	out := api.DriveMap{Drives: []api.DriveRoute{}}
	if _, err := s.FillDriveRoutes(ctx, &carID, r, routeFillBudget); err != nil {
		return out, err
	}
	tags, untagged := f.args()
	startPlaces, endPlaces, bothWays := places.args()
	rows, err := s.db.Query(ctx, `
		SELECT d.id, d.start_date, d.distance::float8,
		       `+placeLabel("sg", "sa")+`, d.start_geofence_id, d.start_address_id,
		       `+placeLabel("eg", "ea")+`, d.end_geofence_id, d.end_address_id,
		       sp.latitude::float8, sp.longitude::float8, ep.latitude::float8, ep.longitude::float8,
		       x.polyline, x.drive_id IS NULL
		FROM public.drives d
		LEFT JOIN tesymate.drive_route x ON x.drive_id = d.id
		LEFT JOIN public.positions sp ON sp.id = d.start_position_id
		LEFT JOIN public.positions ep ON ep.id = d.end_position_id
		LEFT JOIN public.addresses sa ON sa.id = d.start_address_id
		LEFT JOIN public.addresses ea ON ea.id = d.end_address_id
		LEFT JOIN public.geofences sg ON sg.id = d.start_geofence_id
		LEFT JOIN public.geofences eg ON eg.id = d.end_geofence_id
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
		  AND `+tagFilterSQL("'drive'", "d.id", 5, 6)+` AND `+placeFilterSQL("d", 7, 8, 9)+`
		ORDER BY d.start_date DESC, d.id DESC
		LIMIT $4`, carID, r.From, r.To, limit+1, tags, untagged, startPlaces, endPlaces, bothWays)
	if err != nil {
		return out, err
	}
	pending := 0
	out.Drives, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.DriveRoute, error) {
		var d api.DriveRoute
		var sGeo, sAddr, eGeo, eAddr *int32
		var poly *string
		var missing bool
		d.Start, d.End = &api.Place{}, &api.Place{}
		err := row.Scan(&d.Id, &d.StartDate, &d.DistanceKm,
			&d.Start.Label, &sGeo, &sAddr, &d.End.Label, &eGeo, &eAddr,
			&d.StartLat, &d.StartLng, &d.EndLat, &d.EndLng, &poly, &missing)
		d.Start.GeofenceId, d.Start.AddressId = intp(sGeo), intp(sAddr)
		d.End.GeofenceId, d.End.AddressId = intp(eGeo), intp(eAddr)
		if poly != nil {
			d.Polyline = *poly
		}
		if d.DistanceKm != nil {
			d.DistanceKm = ptr(round1(*d.DistanceKm))
		}
		if missing {
			pending++
		}
		return d, err
	})
	if err != nil {
		return out, err
	}
	if len(out.Drives) > limit {
		out.Drives, out.Truncated = out.Drives[:limit], true
	}
	if pending > 0 {
		out.Pending = &pending
	}
	return out, nil
}

type latLng struct{ lat, lng float64 }

// simplifyRoute keeps the points that matter for drawing at about tolMeters (Douglas–Peucker on
// a local equirectangular projection, accurate enough for one drive), then thins evenly to at
// most maxPoints. Repeated points (a parked car keeps reporting) are dropped first.
func simplifyRoute(path []latLng, tolMeters float64, maxPoints int) []latLng {
	pts := make([]latLng, 0, len(path))
	for _, p := range path {
		if len(pts) == 0 || pts[len(pts)-1] != p {
			pts = append(pts, p)
		}
	}
	if len(pts) <= 2 {
		return pts
	}
	cos := math.Cos(pts[0].lat * math.Pi / 180)
	xy := func(p latLng) (float64, float64) {
		return p.lng * math.Pi / 180 * earthRadiusM * cos, p.lat * math.Pi / 180 * earthRadiusM
	}
	keep := make([]bool, len(pts))
	keep[0], keep[len(pts)-1] = true, true
	type span struct{ a, b int }
	stack := []span{{0, len(pts) - 1}}
	for len(stack) > 0 {
		sp := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		ax, ay := xy(pts[sp.a])
		bx, by := xy(pts[sp.b])
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		far, farD := -1, tolMeters
		for i := sp.a + 1; i < sp.b; i++ {
			px, py := xy(pts[i])
			var d float64
			if l2 == 0 {
				d = math.Hypot(px-ax, py-ay)
			} else {
				t := math.Max(0, math.Min(1, ((px-ax)*dx+(py-ay)*dy)/l2))
				d = math.Hypot(px-(ax+t*dx), py-(ay+t*dy))
			}
			if d > farD {
				far, farD = i, d
			}
		}
		if far >= 0 {
			keep[far] = true
			stack = append(stack, span{sp.a, far}, span{far, sp.b})
		}
	}
	out := make([]latLng, 0, len(pts))
	for i, k := range keep {
		if k {
			out = append(out, pts[i])
		}
	}
	if len(out) > maxPoints {
		thin := make([]latLng, 0, maxPoints)
		step := float64(len(out)-1) / float64(maxPoints-1)
		for i := range maxPoints {
			thin = append(thin, out[int(math.Round(float64(i)*step))])
		}
		out = thin
	}
	return out
}

// encodePolyline writes Google's encoded polyline format with precision 5.
func encodePolyline(pts []latLng) string {
	var b strings.Builder
	var plat, plng int64
	enc := func(v int64) {
		u := uint64(v << 1)
		if v < 0 {
			u = ^u
		}
		for u >= 0x20 {
			b.WriteByte(byte((0x20 | (u & 0x1f)) + 63))
			u >>= 5
		}
		b.WriteByte(byte(u + 63))
	}
	for _, p := range pts {
		lat, lng := int64(math.Round(p.lat*polylinePrecFact)), int64(math.Round(p.lng*polylinePrecFact))
		enc(lat - plat)
		enc(lng - plng)
		plat, plng = lat, lng
	}
	return b.String()
}
