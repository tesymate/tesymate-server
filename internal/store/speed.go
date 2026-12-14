package store

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

const (
	speedBands      = 14 // 0–10 … 120–130, 130+
	speedBandWidth  = 10
	speedChunk      = 200 // drives per analysis query; about a second on a busy car
	maxSampleGapSec = 30  // a longer gap between positions is a stop or lost signal, not driving
)

// FillDriveSpeed analyzes finished drives that have no entry in tesymate.drive_speed yet.
// It is safe to call concurrently; callers wait for a running fill instead of repeating it.
func (s *Store) FillDriveSpeed(ctx context.Context, carID *int32) (int, error) {
	s.speedMu.Lock()
	defer s.speedMu.Unlock()
	total := 0
	for {
		rows, err := s.db.Query(ctx, `
			SELECT d.id FROM public.drives d
			LEFT JOIN tesymate.drive_speed ds ON ds.drive_id = d.id
			WHERE d.end_date IS NOT NULL AND ds.drive_id IS NULL AND ($1::int IS NULL OR d.car_id = $1)
			ORDER BY d.id LIMIT $2`, carID, speedChunk)
		if err != nil {
			return total, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil || len(ids) == 0 {
			return total, err
		}
		if err := s.analyzeDrives(ctx, ids); err != nil {
			return total, err
		}
		total += len(ids)
	}
}

func (s *Store) analyzeDrives(ctx context.Context, ids []int32) error {
	rows, err := s.db.Query(ctx, `
		WITH p AS (
			SELECT p.drive_id, least(floor(p.speed / $2::float8), $3 - 1)::int AS band,
			       least(extract(epoch FROM lead(p.date) OVER (PARTITION BY p.drive_id ORDER BY p.date) - p.date), $4) AS dt
			FROM public.positions p
			WHERE p.drive_id = ANY($1) AND p.speed IS NOT NULL
		)
		SELECT drive_id, band, round(sum(dt))::int FROM p WHERE dt IS NOT NULL GROUP BY 1, 2`,
		ids, speedBandWidth, speedBands, maxSampleGapSec)
	if err != nil {
		return err
	}
	secs := map[int32][]int32{}
	for _, id := range ids {
		secs[id] = make([]int32, speedBands) // drives without positions still get a row
	}
	var id, band, sec int32
	if _, err := pgx.ForEachRow(rows, []any{&id, &band, &sec}, func() error {
		if band >= 0 && band < speedBands {
			secs[id][band] += sec
		}
		return nil
	}); err != nil {
		return err
	}

	batch := &pgx.Batch{}
	for id, sv := range secs {
		batch.Queue(`
			INSERT INTO tesymate.drive_speed (drive_id, car_id, start_date, seconds)
			SELECT id, car_id, start_date, $2 FROM public.drives WHERE id = $1
			ON CONFLICT (drive_id) DO UPDATE SET seconds = EXCLUDED.seconds`, id, sv)
	}
	return s.db.SendBatch(ctx, batch).Close()
}

func (s *Store) SpeedStats(ctx context.Context, carID int32, r Range) (api.SpeedStats, error) {
	out := api.SpeedStats{Bands: []api.SpeedBand{}, Fastest: []api.Drive{}}
	if _, err := s.FillDriveSpeed(ctx, &carID); err != nil {
		return out, err
	}

	var km float64
	var bands []int64
	if err := s.db.QueryRow(ctx, `
		WITH d AS (
			SELECT ds.seconds, dr.distance, dr.speed_max
			FROM tesymate.drive_speed ds JOIN public.drives dr ON dr.id = ds.drive_id
			WHERE ds.car_id = $1 AND ds.start_date >= $2 AND ds.start_date < $3
		)
		SELECT count(*)::int, coalesce(sum(distance), 0)::float8, max(speed_max)::int,
		       coalesce((SELECT array_agg(s ORDER BY i) FROM (
		         SELECT i, sum(seconds[i])::bigint AS s FROM d, generate_series(1, $4) AS i GROUP BY i) x), '{}')
		FROM d`, carID, r.From, r.To, speedBands,
	).Scan(&out.Drives, &km, &out.MaxSpeedKmh, &bands); err != nil {
		return out, err
	}
	out.Bands, out.Hours = speedBandList(bands)
	if out.Hours > 0 {
		out.AvgSpeedKmh = ptr(math.Round(km / out.Hours))
	}
	out.Hours = round1(out.Hours)

	rows, err := s.db.Query(ctx, driveSelect+`
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3
		  AND d.speed_max IS NOT NULL
		ORDER BY d.speed_max DESC, d.start_date DESC LIMIT 5`, carID, r.From, r.To)
	if err != nil {
		return out, err
	}
	out.Fastest, err = pgx.CollectRows(rows, scanDrive)
	return out, err
}

// speedBandList turns seconds per band into hours and shares; trailing empty bands are dropped.
func speedBandList(seconds []int64) ([]api.SpeedBand, float64) {
	var total int64
	last := -1
	for i, v := range seconds {
		total += v
		if v > 0 {
			last = i
		}
	}
	out := []api.SpeedBand{}
	if total == 0 {
		return out, 0
	}
	for i := 0; i <= last; i++ {
		b := api.SpeedBand{
			From:    i * speedBandWidth,
			Hours:   round1(float64(seconds[i]) / 3600),
			Percent: round1(float64(seconds[i]) / float64(total) * 100),
		}
		if i < speedBands-1 {
			b.To = ptr((i + 1) * speedBandWidth)
		}
		out = append(out, b)
	}
	return out, float64(total) / 3600
}
