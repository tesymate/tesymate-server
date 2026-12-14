package store

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

type updateRow struct {
	start   time.Time
	end     *time.Time
	version *string
}

func (s *Store) SoftwareHistory(ctx context.Context, carID int32, now time.Time) (api.SoftwareHistory, error) {
	rows, err := s.db.Query(ctx, `
		SELECT start_date, end_date, version FROM public.updates
		WHERE car_id = $1 ORDER BY start_date, id`, carID)
	if err != nil {
		return api.SoftwareHistory{}, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (updateRow, error) {
		var u updateRow
		err := row.Scan(&u.start, &u.end, &u.version)
		u.start = u.start.UTC()
		if u.end != nil {
			e := u.end.UTC()
			u.end = &e
		}
		return u, err
	})
	if err != nil {
		return api.SoftwareHistory{}, err
	}
	return softwareHistory(list, now.UTC()), nil
}

// softwareHistory turns update rows (oldest first) into the response (newest first).
func softwareHistory(rows []updateRow, now time.Time) api.SoftwareHistory {
	out := api.SoftwareHistory{Updates: []api.SoftwareUpdate{}}
	var installs []time.Time
	var installMin float64
	var installN int

	items := make([]api.SoftwareUpdate, 0, len(rows))
	for i, r := range rows {
		if r.version == nil || *r.version == "" {
			continue
		}
		at := r.start
		if r.end != nil {
			at = *r.end
		}
		u := api.SoftwareUpdate{Version: *r.version, InstalledAt: at}
		dur := at.Sub(r.start).Minutes()
		// The oldest record without an install time is the version TeslaMate first saw.
		u.FirstSeen = i == 0 && dur < 0.5
		if !u.FirstSeen {
			installs = append(installs, at)
			if dur >= 0.5 {
				u.InstallMinutes = ptr(math.Round(dur))
				installMin += dur
				installN++
			}
		}
		items = append(items, u)
	}
	for i := range items {
		next := now
		if i+1 < len(items) {
			next = items[i+1].InstalledAt
		}
		items[i].DaysOnVersion = ptr(round1(next.Sub(items[i].InstalledAt).Hours() / 24))
	}
	for i := len(items) - 1; i >= 0; i-- {
		out.Updates = append(out.Updates, items[i])
	}

	if len(items) > 0 {
		out.CurrentVersion = &items[len(items)-1].Version
	}
	out.UpdateCount = len(installs)
	if len(installs) > 1 {
		span := installs[len(installs)-1].Sub(installs[0]).Hours() / 24
		out.AvgDaysBetween = ptr(round1(span / float64(len(installs)-1)))
	}
	if installN > 0 {
		out.AvgInstallMinutes = ptr(math.Round(installMin / float64(installN)))
	}
	return out
}
