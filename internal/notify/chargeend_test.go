package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }
func iptr(v int) *int        { return &v }

func TestChargeEndData(t *testing.T) {
	end := t0.Add(-30 * time.Second)
	s := ChargeSession{ID: 42, Start: t0.Add(-85 * time.Minute), End: &end, StartLevel: iptr(45), AddedKwh: f64(24.3), UsedKwh: f64(26.4)}
	ist := time.FixedZone("TRT", 3*3600)
	d := chargeEndData(map[string]any{"battery_level": 80, "charge_energy_added_kwh": 24.0}, s, t0, ist)
	if d["charge_id"] != int64(42) || d["duration_minutes"] != 84 || d["start_battery_level"] != 45 ||
		d["charge_energy_added_kwh"] != 24.3 || d["efficiency_percent"] != 92 ||
		d["started_clock"] != "13:35" || d["ended_clock"] != "14:59" || d["battery_level"] != 80 {
		t.Fatalf("%v", d)
	}
	// TeslaMate has not closed the process: the live state's energy, no efficiency, the event time as the end.
	d = chargeEndData(map[string]any{"charge_energy_added_kwh": 3.5}, ChargeSession{ID: 7, Start: t0.Add(-10 * time.Minute)}, t0, time.UTC)
	if d["duration_minutes"] != 10 || d["charge_energy_added_kwh"] != 3.5 || d["ended_clock"] != "12:00" {
		t.Fatalf("%v", d)
	}
	if _, ok := d["efficiency_percent"]; ok {
		t.Fatalf("efficiency without energy used: %v", d)
	}
}

func TestRenderChargeEndDetails(t *testing.T) {
	data := map[string]any{
		"battery_level": 80, "start_battery_level": 45, "charge_energy_added_kwh": 24.34, "charge_id": 42,
		"duration_minutes": 85, "started_clock": "14:05", "ended_clock": "15:30", "efficiency_percent": 92,
	}
	m := Render(Event{Type: TypeChargeLimitReached, Data: data}, "", "tr")
	want := "Şarj sınırına ulaşıldı: %80.\n🔋 %45 → %80 · +24.3 kWh\n⏱ 01:25 · 🕒 14:05 – 15:30\n📊 verim %92"
	if m.Body != want {
		t.Errorf("got %q\nwant %q", m.Body, want)
	}
	m = Render(Event{Type: TypeChargeFinished, Data: data}, "", "en")
	want = "Charging stopped at 80%.\n🔋 45% → 80% · +24.3 kWh\n⏱ 01:25 · 🕒 14:05 – 15:30\n📊 efficiency 92%"
	if m.Body != want {
		t.Errorf("got %q\nwant %q", m.Body, want)
	}
	// Only the process id and the energy: the lines that have values.
	m = Render(Event{Type: TypeChargeLimitReached, Data: map[string]any{"charge_id": 1, "charge_energy_added_kwh": 5.0}}, "", "en")
	if want := "Reached the charge limit: unknown.\n🔋 +5.0 kWh"; m.Body != want {
		t.Errorf("got %q want %q", m.Body, want)
	}
	// Without the process (an older engine, or TeslaMate did not record it): the sentence as before.
	m = Render(Event{Type: TypeChargeLimitReached, Data: map[string]any{"battery_level": 80, "charge_energy_added_kwh": 41.24}}, "", "en")
	if want := "Reached the charge limit: 80%. Added 41.2 kWh."; m.Body != want {
		t.Errorf("got %q want %q", m.Body, want)
	}
}

func TestObserveLiveWaitsForChargeSession(t *testing.T) {
	e, _, _ := newTestEngine(t)
	ctx := context.Background()
	var mu sync.Mutex
	var got []WebhookPayload
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p WebhookPayload
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &p)
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		done <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	chs, _ := e.Store.Channels(ctx)
	ms := e.Store.(*MemStore)
	for _, c := range chs {
		c.Config = map[string]string{"url": srv.URL}
		_, _ = ms.UpdateChannel(ctx, c)
	}

	reads := 0
	e.ChargeSessionWait = time.Millisecond
	e.ChargeSession = func(_ context.Context, carID int32, at time.Time) (ChargeSession, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		s := ChargeSession{ID: 9, Start: at.Add(-time.Hour), StartLevel: iptr(50), AddedKwh: f64(20)}
		if reads >= 3 { // TeslaMate closes the process on the third read
			s.End, s.UsedKwh = &at, f64(22)
		}
		return s, true, nil
	}
	snap := map[string]any{"charging_state": "Charging", "battery_level": 79}
	e.Snapshots = func() map[int32]map[string]any { return map[int32]map[string]any{1: snap} }
	e.ObserveLive(ctx)
	snap = map[string]any{"charging_state": "Complete", "battery_level": 80}
	e.ObserveLive(ctx)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
	mu.Lock()
	defer mu.Unlock()
	if reads != 3 || len(got) != 1 || got[0].Type != TypeChargeLimitReached {
		t.Fatalf("reads %d, got %+v", reads, got)
	}
	if d := got[0].Data; d["charge_id"] != 9.0 || d["efficiency_percent"] != 91.0 || d["duration_minutes"] != 60.0 {
		t.Fatalf("data %v", d)
	}
}

// The engine turns the rated range used into kWh and never passes the range on.
func TestDriveEnergy(t *testing.T) {
	ctx := context.Background()
	d := map[string]any{"distance_km": 26.0, ratedRangeUsedKey: 30.0}
	e := &Engine{Log: slog.New(slog.DiscardHandler)}
	if out := e.driveEnergy(ctx, 1, d); out[ratedRangeUsedKey] != nil || out["energy_used_kwh"] != nil || out["distance_km"] != 26.0 {
		t.Fatalf("no efficiency: %v", out)
	}
	e.CarEfficiency = func(context.Context, int32) (float64, bool, error) { return 0.153, true, nil }
	if out := e.driveEnergy(ctx, 1, d); out[ratedRangeUsedKey] != nil || out["energy_used_kwh"] != 4.6 {
		t.Fatalf("with efficiency: %v", out)
	}
	e.CarEfficiency = func(context.Context, int32) (float64, bool, error) { return 0, false, errors.New("db down") }
	if out := e.driveEnergy(ctx, 1, d); out["energy_used_kwh"] != nil {
		t.Fatalf("error: %v", out)
	}
	if _, ok := d[ratedRangeUsedKey]; !ok {
		t.Fatal("input changed")
	}
}
