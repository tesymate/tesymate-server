package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type relayCall struct {
	EventType   string         `json:"event_type"`
	CollapseKey string         `json:"collapse_key"`
	TTL         int            `json:"ttl"`
	Messages    []RelayMessage `json:"messages"`
}

// captureRelay accepts everything and records the events it was sent.
func captureRelay(t *testing.T) (*Relay, func() []relayCall) {
	var mu sync.Mutex
	var calls []relayCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/events" {
			w.WriteHeader(201)
			return
		}
		var c relayCall
		_ = json.Unmarshal(body, &c)
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		res := []RelayResult{}
		for _, m := range c.Messages {
			res = append(res, RelayResult{m.DeviceHandle, ResultDelivered})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": res})
	}))
	t.Cleanup(srv.Close)
	id, key, _ := NewIdentity()
	return &Relay{BaseURL: srv.URL, ServerID: id, Key: key}, func() []relayCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]relayCall(nil), calls...)
	}
}

// A charge then a drive produce start, refresh and end updates, only for capable
// Android phones, with a per-car collapse key and a short TTL; channels get nothing.
func TestLiveSession(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	relay, calls := captureRelay(t)
	e.Relay = relay
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	pub := priv.PublicKey().Bytes()
	for _, d := range []Device{
		{Handle: "new-android", PublicKey: pub, Platform: "android", Capabilities: []string{CapLiveSession}},
		{Handle: "old-android", PublicKey: pub, Platform: "android"},
		{Handle: "iphone", PublicKey: pub, Platform: "ios", Capabilities: []string{CapLiveSession}},
	} {
		_, _ = st.SaveDevice(ctx, d)
	}
	_ = st.SaveSettings(ctx, Settings{Language: "en", Timezone: "UTC"})
	settings, _ := st.Settings(ctx)

	charging := map[string]any{"state": "charging", "charging_state": "Charging", "battery_level": 62, "charge_limit_soc": 80,
		"charger_power_kw": 11.0, "time_to_full_charge_h": 1.5, "charge_energy_added_kwh": 18.24}
	steps := []struct {
		at   time.Duration
		snap map[string]any
	}{
		{0, charging},
		{30 * time.Second, charging}, // too soon to refresh
		{2 * time.Minute, charging},  // refresh
		{3 * time.Minute, map[string]any{"state": "online", "charging_state": "Complete"}},
		{4 * time.Minute, map[string]any{"state": "driving", "odometer_km": 1000.0, "battery_level": 80}},
		{5 * time.Minute, map[string]any{"state": "driving", "odometer_km": 1002.4, "battery_level": 79, "rated_range_km": 300.0,
			"active_route": map[string]any{"destination": "Home", "minutes_to_arrival": ptrF(12)}}},
	}
	for _, s := range steps {
		e.observeLiveSession(ctx, 1, s.snap, t0.Add(s.at), settings)
	}
	got := calls()
	if len(got) != 5 {
		t.Fatalf("%d relay calls: %+v", len(got), got)
	}
	for _, c := range got {
		if c.EventType != TypeLiveSession || c.CollapseKey != "live-1" || len(c.Messages) != 1 || c.Messages[0].DeviceHandle != "new-android" {
			t.Errorf("%+v", c)
		}
	}
	if got[0].TTL != 300 || got[2].TTL != 3600 {
		t.Errorf("ttl: %d %d", got[0].TTL, got[2].TTL)
	}
	open := func(c relayCall) PushPayload {
		pt, err := Open(priv.Bytes(), c.Messages[0].Ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		var p PushPayload
		_ = json.Unmarshal(pt, &p)
		return p
	}
	if p := open(got[0]); p.Title != "Red: Charging · 62%" || p.Body != "⚡ 11 kW\n🎯 Target 80%\n🕒 Done ~13:30\n🔋 +18.2 kWh" {
		t.Errorf("charge: %q / %q", p.Title, p.Body)
	}
	if p := open(got[2]); p.Data["ended"] != true || p.Data["kind"] != LiveCharge || p.Title != "" {
		t.Errorf("end: %+v", p)
	}
	if p := open(got[4]); p.Title != "Red: Driving · 2.4 km · avg 144 km/h · 1 min" || p.Body != "→ Home 12:17\n79% · 300 km range" {
		t.Errorf("drive: %q / %q", p.Title, p.Body)
	}
	if len(rec.got()) != 0 {
		t.Errorf("channels got %v", rec.got())
	}

	// Switched off: nothing is sent.
	settings.SetEnabled(TypeLiveSession, false)
	e.observeLiveSession(ctx, 2, charging, t0, settings)
	if len(calls()) != 5 {
		t.Error("sent while off")
	}
	// Dispatch refuses the type outright.
	e.Dispatch(ctx, Event{Type: TypeLiveSession, CarID: 1, Time: t0})
	if len(rec.got()) != 0 || len(calls()) != 5 {
		t.Error("dispatched a live update")
	}
}

func TestRenderLiveTurkish(t *testing.T) {
	m := RenderLive(map[string]any{"kind": LiveCharge, "battery_level": 40, "charge_limit_soc": 90}, "Kırmızı", "tr", time.UTC, t0)
	if m.Title != "Kırmızı: Şarj ediliyor · %40" || m.Body != "🎯 Hedef %90" {
		t.Errorf("%q / %q", m.Title, m.Body)
	}
}

func ptrF(v float64) *float64 { return &v }

// A drive refreshes every 30 seconds.
func TestLiveDriveInterval(t *testing.T) {
	e, st, _ := newTestEngine(t)
	ctx := context.Background()
	relay, calls := captureRelay(t)
	e.Relay = relay
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	_, _ = st.SaveDevice(ctx, Device{Handle: "a", PublicKey: priv.PublicKey().Bytes(), Platform: "android", Capabilities: []string{CapLiveSession}})
	settings, _ := st.Settings(ctx)
	drive := map[string]any{"state": "driving", "odometer_km": 100.0}
	for _, at := range []time.Duration{0, 20 * time.Second, 30 * time.Second, 50 * time.Second, 60 * time.Second} {
		e.observeLiveSession(ctx, 1, drive, t0.Add(at), settings)
	}
	if n := len(calls()); n != 3 {
		t.Errorf("%d updates, want 3 (0, 30 and 60 seconds)", n)
	}
}

func TestRenderDriveTurkish(t *testing.T) {
	ist, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC) // 12:00 in Istanbul
	d := liveData(liveState{kind: LiveDrive, since: now.Add(-34 * time.Minute), odometer: 1000}, map[string]any{
		"state": "driving", "odometer_km": 1032.9, "battery_level": 62, "rated_range_km": 245.4,
		"active_route": map[string]any{"destination": "Ev", "minutes_to_arrival": ptrF(17.4), "distance_to_arrival_km": ptrF(18.3),
			"energy_at_arrival_percent": ptrF(41.2), "traffic_delay_min": ptrF(4)},
	}, now)
	m := RenderLive(d, "", "tr", ist, now)
	if m.Title != "Sürüşte · 32,9 km · ort. 58 km/s · 34 dk" {
		t.Errorf("title %q", m.Title)
	}
	if m.Body != "→ Ev 12:17 · 18 km · varışta %41 · +4 dk trafik\n%62 · 245 km menzil" {
		t.Errorf("body %q", m.Body)
	}
	if durationText(72, true) != "1 sa 12 dk" || durationText(120, false) != "2 h" {
		t.Error("durationText")
	}
	// Too short to average: no speed.
	short := liveData(liveState{kind: LiveDrive, since: now.Add(-20 * time.Second), odometer: 1000}, map[string]any{"odometer_km": 1000.3}, now)
	if _, ok := short["avg_speed_kmh"]; ok {
		t.Error("average from a few seconds")
	}
}

// The power gets one decimal from voltage × current × phases when that agrees with
// TeslaMate's whole-kW value, and keeps the whole number when it does not.
func TestChargePowerKW(t *testing.T) {
	for _, c := range []struct {
		f    map[string]any
		want float64
	}{
		{map[string]any{"charger_power_kw": 9.0, "charger_voltage_v": 229, "charger_current_a": 13, "charger_phases": 3}, 8.9},
		{map[string]any{"charger_power_kw": 9.0, "charger_voltage_v": 233, "charger_current_a": 13, "charger_phases": 3}, 9.1},
		{map[string]any{"charger_power_kw": 7.0, "charger_voltage_v": 230, "charger_current_a": 32, "charger_phases": 1}, 7.4},
		{map[string]any{"charger_power_kw": 11.0, "charger_voltage_v": 230, "charger_current_a": 16, "charger_phases": 2}, 11}, // phases misreported
		{map[string]any{"charger_power_kw": 120.0, "charger_voltage_v": 400, "charger_current_a": 0}, 120},                     // DC
		{map[string]any{"charger_power_kw": 7.0}, 7},
	} {
		if got, ok := chargePowerKW(c.f); !ok || got != c.want {
			t.Errorf("%v: %v %v, want %v", c.f, got, ok, c.want)
		}
	}
	if _, ok := chargePowerKW(map[string]any{"charger_voltage_v": 230}); ok {
		t.Error("no reported power should give no power")
	}
	m := RenderLive(map[string]any{"kind": LiveCharge, "charger_power_kw": 9.1}, "", "tr", time.UTC, t0)
	if m.Body != "⚡ 9,1 kW" {
		t.Errorf("tr body %q", m.Body)
	}
}
