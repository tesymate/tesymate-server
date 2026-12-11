package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"testing"
	"time"
)

// A charge, then a drive, then parking: consenting iPhones get one start, refreshes and an end
// with plain-text numbers only; the destination never appears, and other phones get no Live
// Activity push.
func TestLiveActivity(t *testing.T) {
	e, st, _ := newTestEngine(t)
	ctx := context.Background()
	relay, calls := captureRelay(t)
	e.Relay = relay
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	pub := priv.PublicKey().Bytes()
	for _, d := range []Device{
		{Handle: "iphone", PublicKey: pub, Platform: "ios", Capabilities: []string{CapLiveActivity}},
		{Handle: "iphone-no-consent", PublicKey: pub, Platform: "ios"},
		{Handle: "android", PublicKey: pub, Platform: "android", Capabilities: []string{CapLiveSession, CapLiveActivity}},
	} {
		_, _ = st.SaveDevice(ctx, d)
	}
	_ = st.SaveSettings(ctx, Settings{Language: "tr", Timezone: "UTC"})
	settings, _ := st.Settings(ctx)

	charging := map[string]any{"state": "charging", "charging_state": "Charging", "battery_level": 62.4, "charge_limit_soc": 80,
		"charger_power_kw": 11.0, "time_to_full_charge_h": 1.5, "charge_energy_added_kwh": 18.24}
	driving := map[string]any{"state": "driving", "odometer_km": 1002.4, "battery_level": 79, "rated_range_km": 300.4,
		"active_route": map[string]any{"destination": "Home", "minutes_to_arrival": ptrF(12), "distance_to_arrival_km": ptrF(8.26),
			"energy_at_arrival_percent": ptrF(74.6), "traffic_delay_min": ptrF(3)}}
	for _, s := range []struct {
		at   time.Duration
		snap map[string]any
	}{
		{0, charging},
		{2 * time.Minute, charging},
		{3 * time.Minute, driving},
		{4 * time.Minute, map[string]any{"state": "online"}},
	} {
		e.observeLiveSession(ctx, 7, s.snap, t0.Add(s.at), settings)
	}

	var la []relayCall
	for _, c := range calls() {
		if c.EventType == TypeLiveActivity {
			la = append(la, c)
		}
	}
	if len(la) != 4 {
		t.Fatalf("%d live activity calls: %+v", len(la), la)
	}
	for _, c := range la {
		if len(c.Messages) != 1 || c.Messages[0].DeviceHandle != "iphone" || c.Messages[0].Ciphertext != "" || c.CollapseKey != "la-7" {
			t.Fatalf("%+v", c)
		}
	}
	push := func(i int) LiveActivityPush { return *la[i].Messages[0].LiveActivity }

	start := push(0)
	if start.Event != LiveActivityStart || start.Key != "7" || start.Attributes["car_id"] != float64(7) {
		t.Errorf("start: %+v", start)
	}
	if start.Alert == nil || start.Alert.Title != "Tesymate" || start.Alert.Body != "Şarj ediliyor · %62" {
		t.Errorf("alert: %+v", start.Alert)
	}
	cs := start.ContentState
	if cs["kind"] != LiveCharge || cs["battery_level"] != float64(62) || cs["charge_limit_soc"] != float64(80) ||
		cs["charger_power_kw"] != float64(11) || cs["charge_energy_added_kwh"] != 18.2 ||
		cs["finish_at"] != float64(t0.Add(90*time.Minute).Unix()) || cs["started_at"] != float64(t0.Unix()) {
		t.Errorf("charge state: %v", cs)
	}
	if start.StaleDate != t0.Add(liveActivityChargeStale).Unix() {
		t.Errorf("stale date %d", start.StaleDate)
	}
	if u := push(1); u.Event != LiveActivityUpdate || u.Alert != nil || u.Attributes != nil {
		t.Errorf("update: %+v", u)
	}

	// The drive after the charge is a new session: a start, which the relay sends to the running
	// activity as an update.
	drive := push(2)
	if drive.Event != LiveActivityStart || drive.ContentState["kind"] != LiveDrive {
		t.Errorf("drive: %+v", drive)
	}
	ds := drive.ContentState
	if ds["arrive_at"] != float64(t0.Add(15*time.Minute).Unix()) || ds["distance_to_arrival_km"] != 8.3 ||
		ds["energy_at_arrival_percent"] != float64(75) || ds["traffic_delay_min"] != float64(3) || ds["rated_range_km"] != float64(300) {
		t.Errorf("drive state: %v", ds)
	}
	for k, v := range ds {
		if v == "Home" || k == "destination" {
			t.Errorf("the destination left the server: %v", ds)
		}
	}
	if drive.Alert == nil || drive.Alert.Body != "Sürüşte · 0 km" {
		t.Errorf("drive alert: %+v", drive.Alert)
	}

	end := push(3)
	if end.Event != LiveActivityEnd || end.ContentState["ended"] != true || end.ContentState["kind"] != LiveDrive ||
		end.DismissalDate != t0.Add(4*time.Minute+liveActivityDismissIn).Unix() || la[3].TTL != 3600 {
		t.Errorf("end: %+v (ttl %d)", end, la[3].TTL)
	}

	if _, ok := cs["length_unit"]; ok {
		t.Errorf("length unit without miles: %v", cs)
	}
	e.Units = func(context.Context) (Units, error) { return Units{Length: "mi"}, nil }
	e.sendLiveActivity(ctx, 7, LiveActivityUpdate, map[string]any{"kind": LiveDrive, "distance_km": 16.1}, settings, t0)
	if got := calls(); got[len(got)-1].Messages[0].LiveActivity.ContentState["length_unit"] != "mi" {
		t.Errorf("miles: %+v", got[len(got)-1].Messages[0].LiveActivity)
	}

	// The live switch turns it off too.
	settings.SetEnabled(TypeLiveSession, false)
	n := len(calls())
	e.observeLiveSession(ctx, 8, charging, t0, settings)
	if len(calls()) != n {
		t.Error("sent while off")
	}
}

// A phone the relay reports gone is forgotten; any other result leaves the phone alone, so a
// missing activity or an older relay does not mark it as failing.
func TestLiveActivityResults(t *testing.T) {
	e, st, _ := newTestEngine(t)
	ctx := context.Background()
	relay, _ := captureRelay(t)
	e.Relay = relay
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	_, _ = st.SaveDevice(ctx, Device{Handle: "iphone", PublicKey: priv.PublicKey().Bytes(), Platform: "ios", Capabilities: []string{CapLiveActivity}})
	settings, _ := st.Settings(ctx)
	e.sendLiveActivity(ctx, 1, LiveActivityUpdate, map[string]any{"kind": LiveCharge}, settings, t0)
	ds, _ := st.Devices(ctx)
	if len(ds) != 1 || ds[0].LastStatus != nil {
		t.Errorf("devices after a delivered live activity: %+v", ds)
	}
}
