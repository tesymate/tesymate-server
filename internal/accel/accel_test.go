package accel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/live"
)

// fakeSource stands in for the hub: a fixed snapshot and patches the test sends with chosen times.
type fakeSource struct {
	speed any
	ch    chan live.Patch
}

func (f *fakeSource) Snapshot(int32) (map[string]any, bool) {
	return map[string]any{"speed_kmh": f.speed}, true
}

func (f *fakeSource) Subscribe(int32) (<-chan live.Patch, func()) { return f.ch, func() {} }

type fakeSaver struct {
	mu  sync.Mutex
	got []api.AccelRunInput
	err error
}

func (f *fakeSaver) CreateAccelRun(_ context.Context, _ int32, in api.AccelRunInput) (api.AccelRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, in)
	return api.AccelRun{Id: int32(len(f.got)), ElapsedMs: in.ElapsedMs, Method: *in.Method}, f.err
}

func setup(speed any) (*Engine, *fakeSource, *fakeSaver) {
	src := &fakeSource{speed: speed, ch: make(chan live.Patch, 64)}
	sav := &fakeSaver{}
	return New(src, sav, slog.New(slog.NewTextHandler(io.Discard, nil))), src, sav
}

var t0 = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

// drive sends whole km/h readings one second apart, starting one second after t0.
func drive(src *fakeSource, kmh ...any) {
	for i, v := range kmh {
		src.ch <- live.Patch{"speed_kmh": v, "updated_at": t0.Add(time.Duration(i+1) * time.Second)}
	}
}

// waitFor polls the timer until it reaches a final state.
func waitFor(t *testing.T, e *Engine, state string) api.AccelLive {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s := e.State(1); s.State == state {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state = %+v, want %s", e.State(1), state)
	return api.AccelLive{}
}

func TestLiveRun(t *testing.T) {
	e, src, sav := setup(nil) // a parked car has no speed
	events, cancel := e.Subscribe(1)
	defer cancel()

	armed, err := e.Arm(1, 100)
	if err != nil || armed.State != StateArmed {
		t.Fatalf("arm = %+v, %v", armed, err)
	}
	// Standing, then 22, 45, 68, 90, 104 km/h a second apart.
	drive(src, 0, 0, 22, 45, 68, 90, 104)
	done := waitFor(t, e, StateDone)

	// Start: 22 km/h at 3 s extended back at 23 km/h/s → 2.043 s; 100 km/h: 90 at 6 s, 104 at
	// 7 s → 6.714 s. Time 4.670 s (milliseconds cut, not rounded).
	if done.ElapsedMs == nil || *done.ElapsedMs != 4670 {
		t.Fatalf("elapsed = %d, want 4670", *done.ElapsedMs)
	}
	if done.Run == nil || done.Run.Method != "mqtt" || done.Reason != nil {
		t.Fatalf("done = %+v", done)
	}
	in := sav.got[0]
	if d := in.StartedAt.Sub(t0.Add(2043 * time.Millisecond)); d < 0 || d > time.Millisecond {
		t.Fatalf("started_at = %v", in.StartedAt)
	}
	curve := *in.Curve
	if len(curve) != 6 || curve[0].Kmh != 0 || curve[len(curve)-1].Kmh != 100 || curve[len(curve)-1].Ms != 4670 {
		t.Fatalf("curve = %+v", curve)
	}
	if in.Splits == nil || (*in.Splits)[0].Kmh != 50 {
		t.Fatalf("splits = %+v", in.Splits)
	}
	if *in.PeakAccelG < 0.6 || *in.PeakAccelG > 0.7 { // 23 km/h per second = 0.65 g
		t.Fatalf("peak = %v", *in.PeakAccelG)
	}

	// Subscribers saw armed, running and done in order.
	var seen []string
	for len(seen) < 8 {
		select {
		case s := <-events:
			if len(seen) == 0 || seen[len(seen)-1] != s.State {
				seen = append(seen, s.State)
			}
		case <-time.After(100 * time.Millisecond):
			goto check
		}
	}
check:
	if len(seen) != 3 || seen[0] != StateArmed || seen[1] != StateRunning || seen[2] != StateDone {
		t.Fatalf("events = %v", seen)
	}
}

func TestLiveAborts(t *testing.T) {
	t.Run("lifted", func(t *testing.T) {
		e, src, sav := setup(0)
		_, _ = e.Arm(1, 100)
		drive(src, 0, 20, 45, 30)
		s := waitFor(t, e, StateAborted)
		if *s.Reason != ReasonLifted || len(sav.got) != 0 {
			t.Fatalf("aborted = %+v", s)
		}
	})
	t.Run("parked", func(t *testing.T) {
		e, src, _ := setup(0)
		_, _ = e.Arm(1, 100)
		drive(src, 0, 20, 45)
		src.ch <- live.Patch{"shift_state": "P", "updated_at": t0.Add(5 * time.Second)}
		if s := waitFor(t, e, StateAborted); *s.Reason != ReasonStopped {
			t.Fatalf("aborted = %+v", s)
		}
	})
	t.Run("save failed", func(t *testing.T) {
		e, src, sav := setup(0)
		sav.err = errors.New("db down")
		_, _ = e.Arm(1, 100)
		drive(src, 0, 25, 50, 75, 100)
		if s := waitFor(t, e, StateDone); s.Reason == nil || *s.Reason != ReasonSaveFailed || s.Run != nil {
			t.Fatalf("done = %+v", s)
		}
	})
}

func TestArmAndCancel(t *testing.T) {
	e, src, _ := setup(35)
	if _, err := e.Arm(1, 100); !errors.Is(err, ErrMoving) {
		t.Fatalf("arm while moving = %v", err)
	}
	src.speed = 0
	if _, err := e.Arm(1, 100); err != nil {
		t.Fatal(err)
	}
	// Readings while standing keep the timer armed.
	drive(src, 0, 0)
	time.Sleep(20 * time.Millisecond)
	if s := e.State(1); s.State != StateArmed {
		t.Fatalf("state = %+v", s)
	}
	e.Cancel(1)
	if s := e.State(1); s.State != StateIdle {
		t.Fatalf("after cancel = %+v", s)
	}
	if s := e.State(2); s.State != StateIdle {
		t.Fatalf("other car = %+v", s)
	}
}
