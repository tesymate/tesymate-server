package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Timed acceleration runs (schema in migrate/sql/0007_accel_runs.sql). The live timer
// (internal/accel) saves runs it timed from MQTT; POST /accel-runs still takes runs measured
// elsewhere. The timing from TeslaMate's positions is found on read for each run.

const (
	// The car's readings are looked up this long before and after the phone's launch moment.
	// Before: the phone and server clocks may differ by a few seconds. After: the slowest run the
	// API accepts (60 s) plus that slack.
	accelWindowBefore = 15 * time.Second
	accelWindowAfter  = 75 * time.Second
	// The car counts as standing at or below this speed (TeslaMate stores whole km/h).
	accelStillKmh = 0.5
	// Clock slack: the car's last standing reading may come this long after the phone's launch.
	accelLaunchSlack = 3 * time.Second
)

// SpeedSample is one TeslaMate speed reading: from public.positions, or an MQTT `speed` message
// stamped when this server received it (the live timer, internal/accel).
type SpeedSample struct {
	T   time.Time
	Kmh float64
}

// Timing is a run found in speed readings.
type Timing struct {
	Start, End time.Time
	Ms         int32
	// Readings is how many readings the run rests on, the last standing one included.
	Readings int
}

// TimeRun times a run from the car's own speed readings (sorted by time): from the moment the
// car started to move, near launch, to the moment it reached target. TeslaMate reports whole
// km/h about once a second, so both ends are interpolated: the crossing linearly between the two
// readings around it, the start by extending the first acceleration back to zero (never before
// the last standing reading). ok is false when the readings do not show a run.
func TimeRun(samples []SpeedSample, launch time.Time, target float64) (Timing, bool) {
	z := -1 // last standing reading before the launch
	for i, s := range samples {
		if s.T.After(launch.Add(accelLaunchSlack)) {
			break
		}
		if s.Kmh <= accelStillKmh {
			z = i
		}
	}
	if z < 0 {
		return Timing{}, false
	}
	c := -1 // first reading at or above the target
	for i := z + 1; i < len(samples); i++ {
		if samples[i].Kmh <= accelStillKmh {
			return Timing{}, false // stopped again before the target
		}
		if samples[i].Kmh >= target {
			c = i
			break
		}
	}
	if c < 0 {
		return Timing{}, false
	}

	prev, hit := samples[c-1], samples[c]
	frac := (target - prev.Kmh) / (hit.Kmh - prev.Kmh)
	end := prev.T.Add(time.Duration(frac * float64(hit.T.Sub(prev.T))))

	start := samples[z].T
	if m := z + 1; m+1 <= c {
		a, b := samples[m], samples[m+1]
		if dt := b.T.Sub(a.T).Seconds(); dt > 0 && b.Kmh > a.Kmh {
			back := time.Duration(a.Kmh / ((b.Kmh - a.Kmh) / dt) * float64(time.Second))
			if guess := a.T.Add(-back); guess.After(start) {
				start = guess
			}
		}
	}

	d := end.Sub(start)
	if d < time.Second || d > 60*time.Second {
		return Timing{}, false
	}
	return Timing{Start: start, End: end, Ms: int32(d.Milliseconds()), Readings: c - z + 1}, true
}

// carTiming is TimeRun's time and reading count.
func carTiming(samples []SpeedSample, launch time.Time, target float64) (ms int32, n int, ok bool) {
	t, ok := TimeRun(samples, launch, target)
	return t.Ms, t.Readings, ok
}

func checkAccelInput(in api.AccelRunInput) error {
	switch {
	case math.IsNaN(in.TargetKmh) || in.TargetKmh <= 0 || in.TargetKmh > 400:
		return invalid("target_kmh must be between 0 and 400")
	case in.ElapsedMs < 500 || in.ElapsedMs > 60000:
		return invalid("elapsed_ms must be between 500 and 60000")
	case in.StartedAt.IsZero():
		return invalid("started_at is required")
	case in.StartedAt.After(time.Now().Add(5 * time.Minute)):
		return invalid("started_at is in the future")
	case in.DistanceM != nil && (*in.DistanceM < 0 || math.IsNaN(*in.DistanceM)):
		return invalid("distance_m must not be negative")
	case in.PeakAccelG != nil && (*in.PeakAccelG < 0 || math.IsNaN(*in.PeakAccelG)):
		return invalid("peak_accel_g must not be negative")
	case in.Method != nil && (len(*in.Method) < 1 || len(*in.Method) > 20):
		return invalid("method must be 1 to 20 characters")
	case in.Splits != nil && len(*in.Splits) > 20:
		return invalid("at most 20 splits")
	case in.Curve != nil && len(*in.Curve) > 1000:
		return invalid("at most 1000 curve points")
	}
	return nil
}

// jsonOrNil stores an optional list as jsonb, or NULL when it is missing or empty.
func jsonOrNil[T any](v *[]T) ([]byte, error) {
	if v == nil || len(*v) == 0 {
		return nil, nil
	}
	return json.Marshal(*v)
}

func (s *Store) CreateAccelRun(ctx context.Context, carID int32, in api.AccelRunInput) (api.AccelRun, error) {
	if err := checkAccelInput(in); err != nil {
		return api.AccelRun{}, err
	}
	method := "imu_gps"
	if in.Method != nil {
		method = *in.Method
	}
	splits, err := jsonOrNil(in.Splits)
	if err != nil {
		return api.AccelRun{}, err
	}
	curve, err := jsonOrNil(in.Curve)
	if err != nil {
		return api.AccelRun{}, err
	}
	var id int32
	err = s.db.QueryRow(ctx, `
		INSERT INTO tesymate.accel_runs (car_id, started_at, target_kmh, elapsed_ms, distance_m, peak_accel_g, method, splits, curve)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		carID, in.StartedAt.UTC(), in.TargetKmh, in.ElapsedMs, in.DistanceM, in.PeakAccelG, method, splits, curve).Scan(&id)
	if err != nil {
		return api.AccelRun{}, err
	}
	return s.AccelRun(ctx, carID, id)
}

// accelSelect reads runs with the car's speed readings around each one. $1 is the car.
const accelSelect = `
	SELECT r.id, r.started_at, r.target_kmh, r.elapsed_ms, r.distance_m, r.peak_accel_g, r.method,
	       r.splits, %s, p.ts, p.kmh
	FROM tesymate.accel_runs r
	LEFT JOIN LATERAL (
		SELECT array_agg(pp.date ORDER BY pp.date) AS ts, array_agg(pp.speed::float8 ORDER BY pp.date) AS kmh
		FROM public.positions pp
		WHERE pp.car_id = r.car_id AND pp.speed IS NOT NULL
		  AND pp.date >= (r.started_at AT TIME ZONE 'UTC') - make_interval(secs => %d)
		  AND pp.date <= (r.started_at AT TIME ZONE 'UTC') + make_interval(secs => %d)
	) p ON true
	WHERE r.car_id = $1`

func accelQuery(withCurve bool, tail string) string {
	curve := "NULL::jsonb"
	if withCurve {
		curve = "r.curve"
	}
	return fmt.Sprintf(accelSelect, curve, int(accelWindowBefore.Seconds()), int(accelWindowAfter.Seconds())) + tail
}

func scanAccelRun(row pgx.Row) (api.AccelRun, error) {
	var (
		r           api.AccelRun
		target      float32
		dist, peak  *float32
		splits, crv []byte
		ts          []time.Time
		kmh         []float64
	)
	if err := row.Scan(&r.Id, &r.StartedAt, &target, &r.ElapsedMs, &dist, &peak, &r.Method, &splits, &crv, &ts, &kmh); err != nil {
		return r, err
	}
	r.TargetKmh = round2(float64(target))
	if dist != nil {
		v := round2(float64(*dist))
		r.DistanceM = &v
	}
	if peak != nil {
		v := round2(float64(*peak))
		r.PeakAccelG = &v
	}
	if splits != nil {
		var v []api.AccelSplit
		if err := json.Unmarshal(splits, &v); err != nil {
			return r, err
		}
		r.Splits = &v
	}
	if crv != nil {
		var v []api.AccelPoint
		if err := json.Unmarshal(crv, &v); err != nil {
			return r, err
		}
		r.Curve = &v
	}
	samples := make([]SpeedSample, 0, len(ts))
	for i := range ts {
		if i < len(kmh) {
			samples = append(samples, SpeedSample{T: ts[i].UTC(), Kmh: kmh[i]})
		}
	}
	if ms, n, ok := carTiming(samples, r.StartedAt.UTC(), r.TargetKmh); ok {
		r.CarElapsedMs, r.CarSamples = &ms, &n
	}
	return r, nil
}

// AccelRuns lists the car's runs, newest first, without their curves.
func (s *Store) AccelRuns(ctx context.Context, carID int32, limit int) ([]api.AccelRun, error) {
	rows, err := s.db.Query(ctx, accelQuery(false, ` ORDER BY r.started_at DESC, r.id DESC LIMIT $2`), carID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.AccelRun{}
	for rows.Next() {
		r, err := scanAccelRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AccelRun reads one run with its curve.
func (s *Store) AccelRun(ctx context.Context, carID, runID int32) (api.AccelRun, error) {
	r, err := scanAccelRun(s.db.QueryRow(ctx, accelQuery(true, ` AND r.id = $2`), carID, runID))
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return r, err
}

func (s *Store) DeleteAccelRun(ctx context.Context, carID, runID int32) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM tesymate.accel_runs WHERE car_id = $1 AND id = $2`, carID, runID)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}
