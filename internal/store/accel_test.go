package store

import (
	"testing"
	"time"
)

func readings(start time.Time, step time.Duration, kmh ...float64) []SpeedSample {
	out := make([]SpeedSample, len(kmh))
	for i, v := range kmh {
		out[i] = SpeedSample{T: start.Add(time.Duration(i) * step), Kmh: v}
	}
	return out
}

func TestCarTiming(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	// Standing, then 25 km/h per second: 0 at 2 s, 100 km/h at exactly 6 s.
	run := readings(t0, time.Second, 0, 0, 0, 25, 50, 75, 100, 110)
	launch := t0.Add(2 * time.Second)

	ms, n, ok := carTiming(run, launch, 100)
	if !ok || ms != 4000 || n != 5 {
		t.Fatalf("even run = %d ms over %d readings, %v; want 4000, 5", ms, n, ok)
	}

	// The crossing is interpolated between the readings around it: 96.56 km/h (60 mph).
	if ms, _, ok := carTiming(run, launch, 96.56); !ok || ms != 3862 {
		t.Fatalf("60 mph = %d, %v; want 3862", ms, ok)
	}

	// The phone's clock may be a little behind or ahead of the car's.
	if ms, _, ok := carTiming(run, launch.Add(-2*time.Second), 100); !ok || ms != 4000 {
		t.Fatalf("phone behind = %d, %v", ms, ok)
	}

	// The start is extended back from the first acceleration, never before the last standstill.
	late := readings(t0, time.Second, 0, 10, 40, 70, 100)
	if ms, _, ok := carTiming(late, t0, 100); !ok || ms != 3333 {
		t.Fatalf("extended start = %d, %v; want 3333 (start at 0.67 s, 100 km/h at 4 s)", ms, ok)
	}

	// No run: never reached the target, stopped again, or never stood still.
	if _, _, ok := carTiming(readings(t0, time.Second, 0, 20, 40, 60), t0, 100); ok {
		t.Fatal("target not reached")
	}
	if _, _, ok := carTiming(readings(t0, time.Second, 0, 30, 40, 30, 0, 50, 100), t0, 100); ok {
		t.Fatal("stopped again")
	}
	if _, _, ok := carTiming(readings(t0, time.Second, 60, 80, 100), t0, 100); ok {
		t.Fatal("already moving")
	}
	if _, _, ok := carTiming(nil, t0, 100); ok {
		t.Fatal("no readings")
	}
}
