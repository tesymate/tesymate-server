package store

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

const (
	// Stops shorter than this are mostly TeslaMate splitting one trip; the timeline hides them too.
	minVisitMinutes = 15
	maxPlaces       = 25
)

func (s *Store) Places(ctx context.Context, carID int32, r Range) (api.Places, error) {
	out := api.Places{Places: []api.PlaceStats{}}
	rows, err := s.db.Query(ctx, `
		WITH dr AS (
			SELECT d.end_date, lead(d.start_date) OVER w AS next_start, d.end_position_id,
			       d.end_geofence_id, `+placeLabel("g", "a")+` AS label
			FROM public.drives d
			LEFT JOIN public.addresses a ON a.id = d.end_address_id
			LEFT JOIN public.geofences g ON g.id = d.end_geofence_id
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL
			WINDOW w AS (ORDER BY d.start_date, d.id)
		), v AS (
			SELECT label, bool_or(end_geofence_id IS NOT NULL) AS geofence, count(*)::int AS visits,
			       sum(extract(epoch FROM coalesce(next_start, now()) - end_date))::float8 / 3600 AS hours,
			       min(end_date) AS first_visit, max(end_date) AS last_visit,
			       (array_agg(end_position_id ORDER BY end_date DESC))[1] AS pos
			FROM dr
			WHERE label IS NOT NULL AND end_date >= $2 AND end_date < $3
			  AND coalesce(next_start, now()) - end_date >= make_interval(mins => $4)
			GROUP BY label
		), c AS (
			SELECT `+placeLabel("g", "a")+` AS label, count(*)::int AS charges,
			       sum(cp.charge_energy_added)::float8 AS energy
			FROM public.charging_processes cp
			LEFT JOIN public.addresses a ON a.id = cp.address_id
			LEFT JOIN public.geofences g ON g.id = cp.geofence_id
			WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL AND cp.start_date >= $2 AND cp.start_date < $3
			GROUP BY 1
		)
		SELECT v.label, v.geofence, v.visits, v.hours, v.first_visit, v.last_visit,
		       coalesce(c.charges, 0), c.energy, p.latitude::float8, p.longitude::float8
		FROM v
		LEFT JOIN c ON c.label = v.label
		LEFT JOIN public.positions p ON p.id = v.pos
		ORDER BY v.visits DESC, v.hours DESC, v.label`, carID, r.From, r.To, minVisitMinutes)
	if err != nil {
		return out, err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.PlaceStats, error) {
		var p api.PlaceStats
		var lat, lng *float64
		err := row.Scan(&p.Label, &p.Geofence, &p.Visits, &p.Hours, &p.FirstVisit, &p.LastVisit,
			&p.Charges, &p.EnergyAddedKwh, &lat, &lng)
		if p.Visits > 0 {
			p.AvgStayMinutes = ptr(math.Round(p.Hours * 60 / float64(p.Visits)))
		}
		p.Hours = round1(p.Hours)
		if p.EnergyAddedKwh != nil {
			p.EnergyAddedKwh = ptr(round1(*p.EnergyAddedKwh))
		}
		if lat != nil && lng != nil {
			p.Location = &api.Location{Latitude: *lat, Longitude: *lng}
		}
		p.FirstVisit, p.LastVisit = p.FirstVisit.UTC(), p.LastVisit.UTC()
		return p, err
	})
	if err != nil {
		return out, err
	}
	out.TotalPlaces = len(all)
	for _, p := range all {
		out.TotalVisits += p.Visits
	}
	out.Places = all[:min(maxPlaces, len(all))]
	return out, nil
}
