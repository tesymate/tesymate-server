package notify

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A car with settings of its own uses them for per-car types and thresholds; other cars
// and server-wide types follow the general settings.
func TestForCar(t *testing.T) {
	st := Settings{Language: "en", Disabled: []string{TypeWindowOpen, TypeMQTTLost}, Params: Params{"unlocked_minutes": 20, "mqtt_lost_minutes": 30}}
	st.SetEnabled(TypeWeeklySummary, true)

	if got := st.ForCar(2); !got.Enabled(TypeWeeklySummary) || got.Enabled(TypeWindowOpen) || got.Params.Get("unlocked_minutes") != 20 {
		t.Fatalf("no own settings: %+v", got)
	}
	st.SetCarEnabled(2, TypeWindowOpen, true) // copied from the general settings, then changed
	st.SetCarEnabled(2, TypeWeeklySummary, false)
	st.SetCarEnabled(2, TypeMQTTLost, true) // server-wide: ignored
	if msg := st.MergeCarParams(2, map[string]float64{"weekly_summary_day": 3, "mqtt_lost_minutes": 60}); msg != "" {
		t.Fatal(msg)
	}
	car := st.ForCar(2)
	if !car.Enabled(TypeWindowOpen) || car.Enabled(TypeWeeklySummary) || car.Enabled(TypeMQTTLost) {
		t.Errorf("car 2 events: disabled=%v switched=%v", car.Disabled, car.Switched)
	}
	if car.Params.Get("unlocked_minutes") != 20 || car.Params.Get("weekly_summary_day") != 3 || car.Params.Get("mqtt_lost_minutes") != 30 {
		t.Errorf("car 2 params: %v", car.Params)
	}
	if other := st.ForCar(1); other.Enabled(TypeWindowOpen) || !other.Enabled(TypeWeeklySummary) || other.Params.Get("weekly_summary_day") != 1 {
		t.Errorf("car 1 changed: %+v", other)
	}
	if server := st.ForCar(0); server.Enabled(TypeMQTTLost) {
		t.Error("server-wide events must follow the general settings")
	}
	// A general change after the car has its own does not reach it.
	st.SetEnabled(TypeWindowOpen, true)
	st.Params["unlocked_minutes"] = 5
	st.SetEnabled(TypeCarUnlocked, false)
	if car := st.ForCar(2); !car.Enabled(TypeCarUnlocked) || car.Params.Get("unlocked_minutes") != 20 {
		t.Errorf("general change leaked into car 2: %+v", car)
	}
	if msg := st.MergeCarParams(2, map[string]float64{"weekly_summary_day": 8}); msg == "" {
		t.Error("out of range accepted")
	}
	// Only departures from the default are stored: weekly_summary starts on, so "off" is an entry;
	// window_open starts on, so "on" is none.
	if c := st.Cars[2]; len(c.Disabled) != 1 || c.Disabled[0] != TypeWeeklySummary || len(c.Switched) != 0 {
		t.Errorf("stored: %+v", st.Cars[2])
	}
}

func TestDispatchPerCar(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	settings := Settings{Language: "en"}
	settings.SetCarEnabled(2, TypeWindowOpen, false)
	_ = st.SaveSettings(ctx, settings)

	e.Dispatch(ctx, Event{Type: TypeWindowOpen, CarID: 2, Time: t0}) // off for car 2
	e.Dispatch(ctx, Event{Type: TypeWindowOpen, CarID: 1, Time: t0}) // general: on
	e.Dispatch(ctx, Event{Type: TypeServerUpdate, Time: t0, Key: "s:9"})
	if got := rec.got(); !slices.Equal(got, []string{TypeWindowOpen, TypeServerUpdate}) {
		t.Fatalf("got %v", got)
	}
}

// The owner's example: weekly summary on Monday for one car, off for the other.
func TestWeeklySummaryPerCar(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	var cars []int32
	e.Summary = func(_ context.Context, carID int32, from, to time.Time) (Summary, error) {
		if to.Sub(from) == 7*24*time.Hour && !slices.Contains(cars, carID) {
			cars = append(cars, carID)
		}
		return Summary{}, nil
	}
	mon := time.Date(2026, 11, 30, 9, 5, 0, 0, time.UTC) // a Monday
	e.Now = func() time.Time { return mon }
	e.Snapshots = func() map[int32]map[string]any { return map[int32]map[string]any{1: {}, 2: {}} }
	settings := Settings{Language: "en", Timezone: "UTC", Params: Params{"weekly_summary_day": 1, "weekly_summary_time": 9 * 60}}
	settings.SetEnabled(TypeWeeklySummary, true)
	settings.SetCarEnabled(2, TypeWeeklySummary, false)
	_ = st.SaveSettings(ctx, settings)

	e.ObserveLive(ctx)
	if !slices.Equal(cars, []int32{1}) || len(rec.got()) != 1 {
		t.Fatalf("summaries for %v, sent %v", cars, rec.got())
	}
}
