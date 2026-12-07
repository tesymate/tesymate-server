package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type hookRecorder struct {
	mu    sync.Mutex
	types []string
}

func (h *hookRecorder) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p WebhookPayload
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &p)
		h.mu.Lock()
		h.types = append(h.types, p.Type)
		h.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (h *hookRecorder) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.types...)
}

func newTestEngine(t *testing.T) (*Engine, *MemStore, *hookRecorder) {
	st := NewMemStore()
	rec := &hookRecorder{}
	srv := rec.server(t)
	_, _ = st.CreateChannel(context.Background(), Channel{Kind: KindWebhook, Name: "hook", Enabled: true, Config: map[string]string{"url": srv.URL}})
	now := t0
	e := &Engine{
		Store: st, Sender: &Sender{}, Log: slog.New(slog.DiscardHandler),
		CarNames: func(context.Context) (map[int32]CarLabel, error) { return map[int32]CarLabel{1: {Name: "Red"}}, nil },
		Now:      func() time.Time { return now },
	}
	return e, st, rec
}

func TestDispatchFiltersAndDedupes(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	_ = st.SaveSettings(ctx, Settings{Language: "en", Disabled: []string{TypeWindowOpen}})

	e.Dispatch(ctx, Event{Type: TypeWindowOpen, CarID: 1, Time: t0})                           // off
	e.Dispatch(ctx, Event{Type: TypeChargeFinished, CarID: 1, Time: t0})                       // sent
	e.Dispatch(ctx, Event{Type: TypeChargeFinished, CarID: 1, Time: t0.Add(time.Minute)})      // cooldown
	e.Dispatch(ctx, Event{Type: TypeChargeFinished, CarID: 1, Time: t0.Add(10 * time.Minute)}) // sent
	e.Dispatch(ctx, Event{Type: TypeServerUpdate, Time: t0, Key: "s:1.2.0"})                   // sent
	e.Dispatch(ctx, Event{Type: TypeServerUpdate, Time: t0.Add(time.Hour), Key: "s:1.2.0"})    // once only
	got := rec.got()
	want := []string{TypeChargeFinished, TypeChargeFinished, TypeServerUpdate}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	chs, _ := st.Channels(ctx)
	if chs[0].LastSuccessAt == nil || chs[0].LastError != nil {
		t.Fatalf("channel result not saved: %+v", chs[0])
	}
}

func TestPeriodicDataStaleAndRecovered(t *testing.T) {
	e, _, rec := newTestEngine(t)
	stale := true
	e.DataHealth = func(context.Context, int32) (DataHealth, bool) {
		return DataHealth{Stale: stale, Reason: "teslamate_not_running", ThresholdHours: 24}, true
	}
	e.Releases = func(context.Context) Releases { return Releases{TeslaMateUpdate: "2.3.0"} }
	ctx := context.Background()
	e.CheckPeriodic(ctx)
	e.CheckPeriodic(ctx) // still stale, release already sent
	stale = false
	e.CheckPeriodic(ctx)
	e.CheckPeriodic(ctx)
	got := rec.got()
	if len(got) != 3 || got[0] != TypeTeslaMateUpdate || got[1] != TypeDataStale || got[2] != TypeDataRecovered {
		t.Fatalf("got %v", got)
	}
}

func TestObserveLiveDispatches(t *testing.T) {
	e, _, rec := newTestEngine(t)
	snap := map[string]any{"charging_state": "Charging", "battery_level": 79}
	e.Snapshots = func() map[int32]map[string]any { return map[int32]map[string]any{1: snap} }
	e.ObserveLive(context.Background())
	snap = map[string]any{"charging_state": "Complete", "battery_level": 80}
	e.ObserveLive(context.Background())
	if got := rec.got(); len(got) != 1 || got[0] != TypeChargeLimitReached {
		t.Fatalf("got %v", got)
	}
}

func TestDispatchToRelayDevices(t *testing.T) {
	e, st, _ := newTestEngine(t)
	ctx := context.Background()
	id, key, _ := NewIdentity()
	srv, _ := fakeRelay(t, key.Public().(ed25519.PublicKey))
	e.Relay = &Relay{BaseURL: srv.URL, ServerID: id, Key: key}
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	_, _ = st.SaveDevice(ctx, Device{Handle: "dh", PublicKey: priv.PublicKey().Bytes(), Platform: "ios"})
	_, _ = st.SaveDevice(ctx, Device{Handle: "gone", PublicKey: priv.PublicKey().Bytes(), Platform: "android"})

	status, err := e.TestDevice(ctx, Device{Handle: "dh", PublicKey: priv.PublicKey().Bytes()})
	if err != nil || status != ResultDelivered {
		t.Fatalf("%q %v", status, err)
	}
	e.Dispatch(ctx, Event{Type: TypeChargeFinished, CarID: 1, Time: t0})
	ds, _ := st.Devices(ctx)
	if len(ds) != 1 || ds[0].Handle != "dh" || ds[0].LastStatus == nil || *ds[0].LastStatus != ResultDelivered {
		t.Fatalf("devices after dispatch: %+v", ds)
	}
}

// A broker that stays away for the threshold fires mqtt_lost once, mqtt_recovered when
// it is back; the lost state survives a restart so the recovery still follows.
func TestMQTTLost(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	now := t0
	e.Now = func() time.Time { return now }
	up := true
	e.MQTTConnected = func() bool { return up }
	tick := func(d time.Duration) { now = now.Add(d); e.ObserveLive(ctx) }

	tick(0)
	up = false
	tick(time.Minute)
	tick(10 * time.Minute)
	if len(rec.got()) != 0 {
		t.Fatalf("early: %v", rec.got())
	}
	tick(6 * time.Minute) // 16 minutes down, default threshold 15
	tick(time.Hour)
	if got := rec.got(); len(got) != 1 || got[0] != TypeMQTTLost {
		t.Fatalf("lost: %v", got)
	}

	// Restart while down, then the broker comes back.
	e2 := &Engine{Store: st, Sender: e.Sender, Log: e.Log, Now: e.Now, MQTTConnected: func() bool { return true }}
	now = now.Add(time.Minute)
	e2.ObserveLive(ctx)
	e2.ObserveLive(ctx)
	if got := rec.got(); len(got) != 2 || got[1] != TypeMQTTRecovered {
		t.Fatalf("recovered: %v", got)
	}
}

// From the reminder time in the owner's zone, for the window, once per car and day.
func TestNotPluggedIn(t *testing.T) {
	st := Settings{Timezone: "Europe/Istanbul", Params: Params{"not_plugged_in_percent": 50, "not_plugged_in_time": 21 * 60}}
	car := map[string]any{"state": "asleep", "battery_level": 42, "plugged_in": false}
	ist, _ := time.LoadLocation("Europe/Istanbul")
	at := func(h, m int) time.Time { return time.Date(2026, 11, 26, h, m, 0, 0, ist).UTC() }

	if _, ok := notPluggedIn(1, car, at(20, 59), st); ok {
		t.Error("before the time")
	}
	ev, ok := notPluggedIn(1, car, at(21, 0), st)
	if !ok || ev.Key != "not_plugged_in:1:2026-11-26" || ev.Data["battery_level"] != 42 {
		t.Fatalf("at the time: %+v", ev)
	}
	if ev2, ok := notPluggedIn(1, car, at(23, 30), st); !ok || ev2.Key != ev.Key {
		t.Error("inside the window, same day key")
	}
	if _, ok := notPluggedIn(1, car, at(0, 30).Add(24*time.Hour), st); ok {
		t.Error("after the window")
	}
	for name, f := range map[string]map[string]any{
		"plugged in":  {"state": "asleep", "battery_level": 42, "plugged_in": true},
		"high enough": {"state": "asleep", "battery_level": 50, "plugged_in": false},
		"driving":     {"state": "driving", "battery_level": 42, "plugged_in": false},
		"unknown":     {"state": "asleep", "battery_level": 42},
	} {
		if _, ok := notPluggedIn(1, f, at(21, 30), st); ok {
			t.Errorf("%s: reminded", name)
		}
	}
	// The same instant is 18:00 in UTC: no reminder for an owner there.
	if _, ok := notPluggedIn(1, car, at(21, 0), Settings{Timezone: "UTC", Params: st.Params}); ok {
		t.Error("time zone ignored")
	}
}

// flakyStore fails its reads while down, like a database that went away.
type flakyStore struct {
	*MemStore
	down bool
}

var errDown = errors.New("database down")

func (f *flakyStore) Settings(ctx context.Context) (Settings, error) {
	if f.down {
		return Settings{}, errDown
	}
	return f.MemStore.Settings(ctx)
}

func (f *flakyStore) Channels(ctx context.Context) ([]Channel, error) {
	if f.down {
		return nil, errDown
	}
	return f.MemStore.Channels(ctx)
}

// The engine keeps the last settings and channels, so it can say the database is gone.
func TestDBUnreachable(t *testing.T) {
	e, ms, rec := newTestEngine(t)
	fs := &flakyStore{MemStore: ms}
	e.Store = fs
	e.PingDB = func(context.Context) error {
		if fs.down {
			return errDown
		}
		return nil
	}
	ctx := context.Background()
	now := t0
	e.Now = func() time.Time { return now }
	tick := func(d time.Duration) { now = now.Add(d); e.ObserveLive(ctx) }

	tick(0) // fills the cache
	fs.down = true
	tick(time.Minute)
	tick(3 * time.Minute)
	if len(rec.got()) != 0 {
		t.Fatalf("early: %v", rec.got())
	}
	tick(2 * time.Minute)
	tick(time.Minute)
	fs.down = false
	tick(time.Minute)
	if got := rec.got(); len(got) != 2 || got[0] != TypeDBUnreachable || got[1] != TypeDBRecovered {
		t.Fatalf("%v", got)
	}
}

// Three failures in a row on one channel are reported through the others, once.
func TestChannelFailing(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	t.Cleanup(bad.Close)
	_, _ = st.CreateChannel(ctx, Channel{Kind: KindWebhook, Name: "broken", Enabled: true, Config: map[string]string{"url": bad.URL}})
	for i := range 5 {
		e.Dispatch(ctx, Event{Type: TypeChargeFinished, CarID: 1, Time: t0.Add(time.Duration(i) * 10 * time.Minute)})
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(rec.got()) < 6 {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	failing := 0
	for _, typ := range rec.got() {
		if typ == TypeChannelFailing {
			failing++
		}
	}
	if failing != 1 || len(rec.got()) != 6 {
		t.Fatalf("%v", rec.got())
	}
}

func TestServerUpdatedAndKeys(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	e.Version = "v0.1.0"
	e.checkVersion(ctx) // first run: remembered only
	e.Version = "v0.2.0"
	e.checkVersion(ctx)
	e.checkVersion(ctx)

	keys := []KeyInfo{{ID: "a", Name: "Phone", CreatedAt: t0}}
	e.Keys = func(context.Context) ([]KeyInfo, error) { return keys, nil }
	e.checkKeys(ctx) // first run: remembered only
	keys = append(keys, KeyInfo{ID: "b", Name: "Tablet", CreatedAt: t0.Add(time.Hour)})
	e.checkKeys(ctx)
	e.checkKeys(ctx)
	if got := rec.got(); len(got) != 2 || got[0] != TypeServerUpdated || got[1] != TypeAPIKeyCreated {
		t.Fatalf("%v", got)
	}
	if v, _ := st.State(ctx, "server_version"); v != "v0.2.0" {
		t.Error(v)
	}
}

func TestWeeklySummary(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	calls := 0
	var ranges [][2]time.Time
	e.Summary = func(_ context.Context, _ int32, from, to time.Time) (Summary, error) {
		calls++
		ranges = append(ranges, [2]time.Time{from, to})
		eff := 0.917
		return Summary{Drives: 12, DistanceKm: 431.6, DurationMin: 300, Charges: 3, EnergyAddedKwh: 70.24, ChargingEfficiency: &eff}, nil
	}
	settings := Settings{Language: "en", Timezone: "UTC", Params: Params{"weekly_summary_day": 4, "weekly_summary_time": 9 * 60}}
	settings.SetEnabled(TypeWeeklySummary, true)
	_ = st.SaveSettings(ctx, settings)
	thu := time.Date(2026, 11, 26, 9, 5, 0, 0, time.UTC) // a Thursday
	e.weeklySummary(ctx, 1, thu.Add(-10*time.Minute), settings)
	e.weeklySummary(ctx, 1, thu, settings)
	e.weeklySummary(ctx, 1, thu.Add(time.Hour), settings)
	// One query, for the seven days before now (no longer compares with the week before).
	if got := rec.got(); len(got) != 1 || got[0] != TypeWeeklySummary || calls != 1 {
		t.Fatalf("%v calls=%d", got, calls)
	}
	week := 7 * 24 * time.Hour
	if len(ranges) != 1 || ranges[0] != [2]time.Time{thu.Add(-week), thu} {
		t.Errorf("ranges %v", ranges)
	}
	// A later time the same week sends at the new time.
	later := settings
	later.Params = Params{"weekly_summary_day": 4, "weekly_summary_time": 18 * 60}
	e.weeklySummary(ctx, 1, thu.Add(9*time.Hour), later)
	e.weeklySummary(ctx, 1, thu.Add(10*time.Hour), later)
	if got := rec.got(); len(got) != 2 || calls != 2 {
		t.Fatalf("moved time: %v calls=%d", got, calls)
	}
	off := settings
	off.SetEnabled(TypeWeeklySummary, false)
	e.weeklySummary(ctx, 2, thu, off)
	if calls != 2 {
		t.Error("queried while off")
	}
}

// Units keep the last value read while TeslaMate's settings cannot be read.
func TestEngineUnitsFallback(t *testing.T) {
	var err error
	e := &Engine{Units: func(context.Context) (Units, error) {
		return Units{Length: "mi", Temperature: "F", Pressure: "psi"}, err
	}}
	ctx := context.Background()
	if u := e.units(ctx); u.Pressure != "psi" || u.Length != "mi" || u.Temperature != "F" {
		t.Fatalf("%+v", u)
	}
	err = errors.New("db down")
	if u := e.units(ctx); u.Pressure != "psi" || u.Length != "mi" || u.Temperature != "F" {
		t.Errorf("after error: %+v", u)
	}
	if u := (&Engine{}).units(ctx); u != (Units{}) {
		t.Errorf("nil hook: %+v", u)
	}
}

// "below 100 %" made the evening reminder fire on almost every evening. The limit is
// 50 %; a higher value saved by an older server reads as the default, and a new one is refused.
func TestNotPluggedInPercentLimit(t *testing.T) {
	if got := (Params{"not_plugged_in_percent": 100}).Get("not_plugged_in_percent"); got != 50 {
		t.Errorf("saved 100 reads as %v, want the default 50", got)
	}
	if got := (Params{"not_plugged_in_percent": 30}).Get("not_plugged_in_percent"); got != 30 {
		t.Errorf("saved 30 reads as %v", got)
	}
	if _, msg := (Params{}).Merge(map[string]float64{"not_plugged_in_percent": 55}); msg == "" {
		t.Error("55 accepted")
	}
	if p, msg := (Params{}).Merge(map[string]float64{"not_plugged_in_percent": 50}); msg != "" || p["not_plugged_in_percent"] != 50 {
		t.Errorf("50 refused: %s", msg)
	}
}

// Car-specific messages start with the car's name, even for a single car; an unnamed car
// goes by its VIN only when there are several, and server-wide events get no prefix.
func TestCarNamePrefix(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		cars map[int32]CarLabel
		id   int32
		want string
	}{
		{"single named car", map[int32]CarLabel{1: {Name: "STESLA", VIN: "5YJ3E7EB0KF000001"}}, 1, "STESLA"},
		{"single unnamed car", map[int32]CarLabel{1: {VIN: "5YJ3E7EB0KF000001"}}, 1, ""},
		{"several cars, named", map[int32]CarLabel{1: {Name: "Red"}, 2: {VIN: "LRW3E7EB0KF000002"}}, 1, "Red"},
		{"several cars, unnamed", map[int32]CarLabel{1: {Name: "Red"}, 2: {VIN: "LRW3E7EB0KF000002"}}, 2, "LRW3E7EB0KF000002"},
		{"server-wide event", map[int32]CarLabel{1: {Name: "Red"}}, 0, ""},
	} {
		e := &Engine{CarNames: func(context.Context) (map[int32]CarLabel, error) { return tc.cars, nil }}
		if got := e.carName(ctx, tc.id); got != tc.want {
			t.Errorf("%s: carName = %q, want %q", tc.name, got, tc.want)
		}
		if tc.want != "" {
			if m := Render(Event{Type: TypeChargeFinished, CarID: tc.id}, e.carName(ctx, tc.id), "en"); !strings.HasPrefix(m.Title, tc.want+": ") {
				t.Errorf("%s: title %q does not start with the car name", tc.name, m.Title)
			}
		}
	}
	if got := (&Engine{CarNames: func(context.Context) (map[int32]CarLabel, error) { return nil, errors.New("db down") }}).carName(ctx, 1); got != "" {
		t.Errorf("error: carName = %q", got)
	}
}

// The battery-low maximum went from 80 % to 50 % and the range from 300 km to 190 km.
// A higher value saved before reads as the new maximum, not the default, and a new one is refused.
func TestBatteryLowLimits(t *testing.T) {
	saved := Params{"battery_low_percent": 70, "battery_low_range_km": 250}
	if got := saved.Get("battery_low_percent"); got != 50 {
		t.Errorf("saved 70 %% reads as %v, want 50", got)
	}
	if got := saved.Get("battery_low_range_km"); got != 190 {
		t.Errorf("saved 250 km reads as %v, want 190", got)
	}
	if got := (Params{}).Get("battery_low_percent"); got != 20 {
		t.Errorf("default %v, want 20", got)
	}
	if got := (Params{"battery_low_percent": 0}).Get("battery_low_percent"); got != 20 {
		t.Errorf("stored 0 reads as %v, want the default 20", got)
	}
	if got := (Params{"battery_low_percent": 95}).Get("battery_low_percent"); got != 20 {
		t.Errorf("95 (never valid) reads as %v, want the default 20", got)
	}
	for k, v := range map[string]float64{"battery_low_percent": 51, "battery_low_range_km": 195} {
		if _, msg := (Params{}).Merge(map[string]float64{k: v}); msg == "" {
			t.Errorf("%s %v accepted", k, v)
		}
	}
	if p, msg := (Params{}).Merge(map[string]float64{"battery_low_percent": 50, "battery_low_range_km": 190}); msg != "" || p.Get("battery_low_percent") != 50 || p.Get("battery_low_range_km") != 190 {
		t.Errorf("maximums refused: %s", msg)
	}
}
