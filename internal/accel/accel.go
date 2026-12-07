// Package accel is the live 0-100 timer (feature accel_live): the app arms it while the
// car stands still, and the server times the run itself from TeslaMate's MQTT speed messages,
// stamped when they arrive. Neither the phone's sensors nor its network delay take part; a
// constant delay between the car and this server cancels out because both ends of the run carry
// it. The resolution is TeslaMate's: whole km/h about once a second, interpolated at both ends.
package accel

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/live"
	"github.com/tesymate/tesymate-server/internal/store"
)

// States and reasons, as in api.AccelLive. Open lists for clients.
const (
	StateIdle    = "idle"
	StateArmed   = "armed"
	StateRunning = "running"
	StateDone    = "done"
	StateAborted = "aborted"

	ReasonLifted     = "lifted"
	ReasonTimeout    = "timeout"
	ReasonStopped    = "stopped"
	ReasonNoData     = "no_data"
	ReasonSaveFailed = "save_failed"
)

const (
	// An armed timer waits this long for the car to move.
	armedTimeout = 5 * time.Minute
	// A run that has not reached the target this long after moving is given up.
	runTimeout = 30 * time.Second
	// The car counts as standing at or below this speed.
	stillKmh = 0.5
	// Slowing this far below the run's peak before the target ends it (the driver lifted).
	liftDropKmh = 12
	g           = 9.80665
)

var (
	ErrMoving = errors.New("the car is moving")
	ErrNoLive = errors.New("no live data for this car yet")
)

// Source is the live state: *live.Hub.
type Source interface {
	Snapshot(carID int32) (map[string]any, bool)
	Subscribe(carID int32) (<-chan live.Patch, func())
}

// Saver stores a finished run: *store.Store.
type Saver interface {
	CreateAccelRun(ctx context.Context, carID int32, in api.AccelRunInput) (api.AccelRun, error)
}

type Engine struct {
	src  Source
	save Saver
	log  *slog.Logger
	now  func() time.Time

	mu   sync.Mutex
	runs map[int32]*run
	subs map[int32]map[chan api.AccelLive]struct{}
}

func New(src Source, save Saver, log *slog.Logger) *Engine {
	return &Engine{
		src: src, save: save, log: log, now: time.Now,
		runs: map[int32]*run{}, subs: map[int32]map[chan api.AccelLive]struct{}{},
	}
}

// State is the car's timer: idle, armed, running, or the last result until armed again.
func (e *Engine) State(carID int32) api.AccelLive {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r := e.runs[carID]; r != nil {
		return r.state
	}
	return api.AccelLive{State: StateIdle}
}

// Arm starts waiting for the car to move. It replaces an armed or finished timer.
func (e *Engine) Arm(carID int32, targetKmh float64) (api.AccelLive, error) {
	snap, ok := e.src.Snapshot(carID)
	if !ok {
		return api.AccelLive{}, ErrNoLive
	}
	if speed(snap["speed_kmh"]) > stillKmh {
		return api.AccelLive{}, ErrMoving
	}
	patches, unsub := e.src.Subscribe(carID)
	now := e.now().UTC()
	r := newRun(targetKmh, now)

	e.mu.Lock()
	if old := e.runs[carID]; old != nil {
		old.close()
	}
	e.runs[carID] = r
	state := r.state
	e.mu.Unlock()

	e.publish(carID, state)
	go e.watch(carID, r, patches, unsub)
	return state, nil
}

// Cancel disarms the timer or clears its last result.
func (e *Engine) Cancel(carID int32) {
	e.mu.Lock()
	r := e.runs[carID]
	delete(e.runs, carID)
	e.mu.Unlock()
	if r != nil {
		r.close()
		e.publish(carID, api.AccelLive{State: StateIdle})
	}
}

// Subscribe returns the car's timer changes and a cancel func.
func (e *Engine) Subscribe(carID int32) (<-chan api.AccelLive, func()) {
	ch := make(chan api.AccelLive, 16)
	e.mu.Lock()
	if e.subs[carID] == nil {
		e.subs[carID] = map[chan api.AccelLive]struct{}{}
	}
	e.subs[carID][ch] = struct{}{}
	e.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			e.mu.Lock()
			delete(e.subs[carID], ch)
			e.mu.Unlock()
		})
	}
}

func (e *Engine) publish(carID int32, s api.AccelLive) {
	e.mu.Lock()
	subs := make([]chan api.AccelLive, 0, len(e.subs[carID]))
	for ch := range e.subs[carID] {
		subs = append(subs, ch)
	}
	e.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- s:
		default: // slow consumer; the app reads the state again when it needs it
		}
	}
}

// watch follows the speed until the run ends, the timer is replaced or it times out.
func (e *Engine) watch(carID int32, r *run, patches <-chan live.Patch, unsub func()) {
	defer unsub()
	deadline := time.NewTimer(armedTimeout)
	defer deadline.Stop()
	for {
		var ev event
		select {
		case <-r.stop:
			return
		case <-deadline.C:
			ev = e.step(carID, r, func() event { return r.abort(ReasonTimeout) })
		case p := <-patches:
			t, _ := p["updated_at"].(time.Time)
			if t.IsZero() {
				t = e.now()
			}
			if sh, ok := p["shift_state"]; ok && (sh == nil || sh == "P") {
				ev = e.step(carID, r, func() event { return r.parked() })
				break
			}
			v, ok := p["speed_kmh"]
			if !ok {
				continue
			}
			ev = e.step(carID, r, func() event { return r.observe(t.UTC(), speed(v)) })
		}
		switch ev {
		case evStarted:
			deadline.Reset(runTimeout)
		case evFinished:
			e.finish(carID, r)
			return
		case evEnded:
			return
		}
	}
}

// step runs f on the run under the lock and publishes the new state if the run is still current.
func (e *Engine) step(carID int32, r *run, f func() event) event {
	e.mu.Lock()
	if e.runs[carID] != r {
		e.mu.Unlock()
		return evEnded
	}
	ev := f()
	state := r.state
	e.mu.Unlock()
	if ev != evNone {
		e.publish(carID, state)
	}
	return ev
}

// finish times the run from the readings and saves it.
func (e *Engine) finish(carID int32, r *run) {
	e.mu.Lock()
	samples := append([]store.SpeedSample(nil), r.samples...)
	target := r.target
	e.mu.Unlock()

	tm, ok := store.TimeRun(samples, samples[len(samples)-1].T, target)
	if !ok {
		e.step(carID, r, func() event { return r.abort(ReasonNoData) })
		return
	}
	in := Summarize(samples, tm, target)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	saved, err := e.save.CreateAccelRun(ctx, carID, in)
	if err != nil {
		e.log.Warn("saving acceleration run failed", "car", carID, "err", err)
	}
	e.step(carID, r, func() event { return r.done(tm, saved, err) })
}

// ---- one run ----

type event int

const (
	evNone event = iota
	evChanged
	evStarted
	evFinished
	evEnded // aborted or done
)

type run struct {
	state   api.AccelLive
	target  float64
	samples []store.SpeedSample // the last standing reading, then the moving ones
	peak    float64
	stop    chan struct{}
	closed  bool
}

func newRun(target float64, now time.Time) *run {
	zero := 0
	return &run{
		state:   api.AccelLive{State: StateArmed, TargetKmh: &target, ArmedAt: &now, SpeedKmh: &zero},
		target:  target,
		samples: []store.SpeedSample{{T: now, Kmh: 0}},
		stop:    make(chan struct{}),
	}
}

func (r *run) close() {
	if !r.closed {
		r.closed = true
		close(r.stop)
	}
}

// observe takes one speed reading. Called with the engine's lock held.
func (r *run) observe(t time.Time, kmh float64) event {
	k := int(math.Round(kmh))
	switch r.state.State {
	case StateArmed:
		r.state.SpeedKmh = &k
		if kmh <= stillKmh {
			r.samples = []store.SpeedSample{{T: t, Kmh: 0}}
			return evNone
		}
		r.samples = append(r.samples, store.SpeedSample{T: t, Kmh: kmh})
		r.peak = kmh
		r.state.State = StateRunning
		r.state.StartedAt = &t
		if kmh >= r.target {
			return evFinished
		}
		return evStarted
	case StateRunning:
		r.state.SpeedKmh = &k
		r.samples = append(r.samples, store.SpeedSample{T: t, Kmh: kmh})
		r.peak = math.Max(r.peak, kmh)
		if kmh >= r.target {
			return evFinished
		}
		if kmh <= stillKmh || r.peak-kmh > liftDropKmh {
			return r.abort(ReasonLifted)
		}
		return evChanged
	}
	return evNone
}

// parked: shifting to park ends a run in progress; an armed timer keeps waiting.
func (r *run) parked() event {
	if r.state.State == StateRunning {
		return r.abort(ReasonStopped)
	}
	return evNone
}

func (r *run) abort(reason string) event {
	if r.state.State != StateArmed && r.state.State != StateRunning {
		return evNone
	}
	r.state.State = StateAborted
	r.state.Reason = &reason
	return evEnded
}

func (r *run) done(tm store.Timing, saved api.AccelRun, err error) event {
	r.state.State = StateDone
	start := tm.Start.UTC()
	ms := tm.Ms
	target := int(math.Round(r.target))
	r.state.StartedAt, r.state.ElapsedMs, r.state.SpeedKmh = &start, &ms, &target
	if err != nil {
		reason := ReasonSaveFailed
		r.state.Reason = &reason
	} else {
		r.state.Run = &saved
	}
	return evEnded
}

// Summarize turns timed readings into a stored run: the curve from the start to the target
// (readings in between, both ends interpolated), the half-way split, distance and peak push.
func Summarize(samples []store.SpeedSample, tm store.Timing, target float64) api.AccelRunInput {
	curve := []api.AccelPoint{{Ms: 0, Kmh: 0}}
	for _, s := range samples {
		if s.T.After(tm.Start) && s.T.Before(tm.End) {
			curve = append(curve, api.AccelPoint{Ms: int32(s.T.Sub(tm.Start).Milliseconds()), Kmh: s.Kmh})
		}
	}
	curve = append(curve, api.AccelPoint{Ms: tm.Ms, Kmh: math.Round(target*100) / 100})

	var dist, peak float64
	half := math.Round(target / 2)
	var splits []api.AccelSplit
	for i := 1; i < len(curve); i++ {
		a, b := curve[i-1], curve[i]
		dt := float64(b.Ms-a.Ms) / 1000
		if dt <= 0 {
			continue
		}
		dist += (a.Kmh + b.Kmh) / 2 / 3.6 * dt
		peak = math.Max(peak, (b.Kmh-a.Kmh)/3.6/dt)
		if splits == nil && a.Kmh < half && b.Kmh >= half {
			ms := float64(a.Ms) + (half-a.Kmh)/(b.Kmh-a.Kmh)*float64(b.Ms-a.Ms)
			splits = []api.AccelSplit{{Kmh: half, Ms: int32(math.Round(ms))}}
		}
	}
	dist = math.Round(dist*10) / 10
	peakG := math.Round(peak/g*100) / 100
	method := "mqtt"
	in := api.AccelRunInput{
		StartedAt: tm.Start.UTC(), TargetKmh: target, ElapsedMs: tm.Ms,
		DistanceM: &dist, PeakAccelG: &peakG, Method: &method, Curve: &curve,
	}
	if splits != nil {
		in.Splits = &splits
	}
	return in
}

func speed(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	}
	return 0 // unknown or cleared: TeslaMate clears the speed when the car parks
}
