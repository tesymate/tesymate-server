package notify

import (
	"maps"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

type step struct {
	at     time.Duration
	set    map[string]any
	expect []string
}

func run(t *testing.T, p Params, base map[string]any, steps []step) {
	t.Helper()
	d := NewDetector()
	f := map[string]any{}
	maps.Copy(f, base)
	for i, s := range steps {
		maps.Copy(f, s.set)
		evs := d.Observe(1, maps.Clone(f), t0.Add(s.at), p)
		var got []string
		for _, e := range evs {
			got = append(got, e.Type)
		}
		if len(got) != len(s.expect) {
			t.Fatalf("step %d: got %v, want %v", i, got, s.expect)
		}
		for j := range got {
			if got[j] != s.expect[j] {
				t.Fatalf("step %d: got %v, want %v", i, got, s.expect)
			}
		}
	}
}

func TestChargingTransitions(t *testing.T) {
	for _, tc := range []struct{ end, want string }{
		{"Complete", TypeChargeLimitReached},
		{"Stopped", TypeChargeFinished},
		{"Disconnected", TypeChargeFinished},
		{"NoPower", TypeChargeInterrupted},
	} {
		run(t, Params{}, map[string]any{"state": "online"}, []step{
			{0, map[string]any{"charging_state": "Charging", "battery_level": 70}, nil},
			{time.Minute, map[string]any{"battery_level": 80}, nil},
			{2 * time.Minute, map[string]any{"charging_state": tc.end}, []string{tc.want}},
			{3 * time.Minute, nil, nil}, // same snapshot again: no repeat
		})
	}
}

// A charge that already ended before the first snapshot (server restart) is not reported.
func TestBaselineDoesNotReplay(t *testing.T) {
	run(t, Params{}, nil, []step{
		{0, map[string]any{"charging_state": "Complete", "update_available": false}, nil},
		{time.Minute, map[string]any{"charging_state": "Disconnected"}, nil},
	})
}

func TestUnlockedAndWindow(t *testing.T) {
	p := Params{"unlocked_minutes": 10, "window_open_minutes": 5}
	run(t, p, map[string]any{"state": "online", "locked": true, "is_user_present": false}, []step{
		{0, map[string]any{"locked": false, "windows_open": true}, nil},
		{4 * time.Minute, nil, nil},
		{5 * time.Minute, nil, []string{TypeWindowOpen}},
		{10 * time.Minute, nil, []string{TypeCarUnlocked}},
		{30 * time.Minute, nil, nil},
		// Someone gets in: the episode ends, a new one starts afterwards.
		{31 * time.Minute, map[string]any{"is_user_present": true}, nil},
		{32 * time.Minute, map[string]any{"is_user_present": false}, nil},
		{42 * time.Minute, nil, []string{TypeCarUnlocked, TypeWindowOpen}},
	})
	// Driving with the doors unlocked never counts.
	run(t, p, map[string]any{"state": "driving", "shift_state": "D", "locked": false}, []step{
		{0, nil, nil}, {time.Hour, nil, nil},
	})
}

func TestTirePressure(t *testing.T) {
	warn := func(fl bool) map[string]any {
		return map[string]any{"tpms_soft_warning": map[string]any{"fl": fl, "fr": false, "rl": false, "rr": false}}
	}
	run(t, Params{}, warn(false), []step{
		{0, nil, nil},
		{time.Minute, warn(true), []string{TypeTirePressureLow}},
		{2 * time.Minute, nil, nil},
		{3 * time.Minute, warn(false), nil},
		{4 * time.Minute, warn(true), []string{TypeTirePressureLow}},
	})
	bars := func(rr float64) map[string]any {
		return map[string]any{"tpms_bar": map[string]any{"fl": 2.9, "fr": 2.9, "rl": 2.9, "rr": rr}}
	}
	run(t, Params{"tire_pressure_min_bar": 2.5}, bars(2.9), []step{
		{0, nil, nil},
		{time.Minute, bars(2.4), []string{TypeTirePressureLow}},
		{2 * time.Minute, bars(2.55), nil}, // inside the hysteresis band: no new alert
		{3 * time.Minute, bars(2.4), nil},
		{4 * time.Minute, bars(2.7), nil},
		{5 * time.Minute, bars(2.3), []string{TypeTirePressureLow}},
	})
}

// A tire already below the threshold when the server starts is a baseline, not news: the
// restart after every server release must not repeat the alert. tpms_bar is not persisted, so
// it may arrive after the first snapshot.
func TestTirePressureBaselineAfterRestart(t *testing.T) {
	bars := func(rr float64) map[string]any {
		return map[string]any{"tpms_bar": map[string]any{"fl": 2.9, "fr": 2.9, "rl": 2.9, "rr": rr}}
	}
	p := Params{"tire_pressure_min_bar": 2.5}
	run(t, p, bars(2.3), []step{
		{0, nil, nil},
		{time.Minute, bars(2.2), nil},
		{2 * time.Minute, bars(2.7), nil},
		{3 * time.Minute, bars(2.3), []string{TypeTirePressureLow}},
	})
	run(t, p, map[string]any{"state": "asleep"}, []step{
		{0, nil, nil},
		{time.Minute, bars(2.3), nil},
		{2 * time.Minute, bars(2.2), nil},
	})
}

func TestCarUpdateKeyedByVersion(t *testing.T) {
	d := NewDetector()
	evs := d.Observe(3, map[string]any{"update_available": true, "update_version": "2026.44.1"}, t0, Params{})
	if len(evs) != 1 || evs[0].Key != "car_update:3:2026.44.1" || evs[0].Data["version"] != "2026.44.1" {
		t.Fatalf("got %+v", evs)
	}
}

func TestUnusualDrain(t *testing.T) {
	p := Params{"drain_percent": 5}
	run(t, p, map[string]any{"state": "asleep"}, []step{
		{0, map[string]any{"battery_level": 80}, nil},
		{2 * time.Hour, map[string]any{"battery_level": 78}, nil},
		{6 * time.Hour, map[string]any{"battery_level": 75}, []string{TypeUnusualDrain}},
		{7 * time.Hour, map[string]any{"battery_level": 70}, nil}, // once per window
		// A drive resets the window.
		{8 * time.Hour, map[string]any{"state": "driving", "shift_state": "D"}, nil},
		{9 * time.Hour, map[string]any{"state": "online", "shift_state": "P", "battery_level": 60}, nil},
		{40 * time.Hour, map[string]any{"battery_level": 58}, nil}, // window ran out: new baseline
		{41 * time.Hour, map[string]any{"battery_level": 53}, []string{TypeUnusualDrain}},
	})
	// Normal standby loss of 1 % a day never alerts.
	run(t, p, map[string]any{"state": "asleep", "battery_level": 80}, []step{
		{0, nil, nil}, {20 * time.Hour, map[string]any{"battery_level": 79}, nil},
		{44 * time.Hour, map[string]any{"battery_level": 78}, nil},
	})
}

// A DC session that ends with the cable still in fires once after the threshold; an
// AC session never does, and unplugging resets it.
func TestSuperchargerIdle(t *testing.T) {
	p := Params{"supercharger_idle_minutes": 5}
	run(t, p, map[string]any{"state": "charging", "plugged_in": true}, []step{
		{0, map[string]any{"charging_state": "Charging", "charger_power_kw": 120.0}, nil},
		{20 * time.Minute, map[string]any{"charger_power_kw": 18.0}, nil}, // tapering
		{30 * time.Minute, map[string]any{"charging_state": "Complete", "charger_power_kw": 0.0, "state": "online"}, []string{TypeChargeLimitReached}},
		{34 * time.Minute, nil, nil},
		{35 * time.Minute, nil, []string{TypeSuperchargerIdle}},
		{50 * time.Minute, nil, nil}, // once
		{51 * time.Minute, map[string]any{"plugged_in": false, "charging_state": "Disconnected"}, nil},
	})
	run(t, p, map[string]any{"state": "charging", "plugged_in": true}, []step{
		{0, map[string]any{"charging_state": "Charging", "charger_power_kw": 11.0}, nil},
		{time.Hour, map[string]any{"charging_state": "Complete", "state": "online"}, []string{TypeChargeLimitReached}},
		{2 * time.Hour, nil, nil},
	})
}

func TestParams(t *testing.T) {
	p := Params{"unlocked_minutes": 0, "drain_percent": 99, "window_open_minutes": 30}
	if p.Get("unlocked_minutes") != 10 || p.Get("drain_percent") != 5 || p.Get("window_open_minutes") != 30 || p.Get("tire_pressure_min_bar") != 0 {
		t.Errorf("defaults: %v %v %v", p.Get("unlocked_minutes"), p.Get("drain_percent"), p.Get("window_open_minutes"))
	}
	got, msg := p.Merge(map[string]float64{"drain_percent": 8, "from_the_future": 3, "tire_pressure_min_bar": 2.4})
	if msg != "" || got["drain_percent"] != 8 || got["tire_pressure_min_bar"] != 2.4 || got["window_open_minutes"] != 30 {
		t.Errorf("merge: %v %q", got, msg)
	}
	if _, ok := got["from_the_future"]; ok {
		t.Error("unknown key kept")
	}
	// Any whole km the owner types, off the stepper's grid.
	if odo, msg := p.Merge(map[string]float64{"odometer_every_km": 17928}); msg != "" || odo.Get("odometer_every_km") != 17928 {
		t.Errorf("odometer step: %v %q", odo, msg)
	}
	// Times of day go up to 23:55, on the app's 5-minute grid (was 23:45).
	for _, k := range []string{"not_plugged_in_time", "daily_summary_time", "weekly_summary_time"} {
		if c, msg := p.Merge(map[string]float64{k: 1435}); msg != "" || c.Get(k) != 1435 {
			t.Errorf("%s 23:55: %v %q", k, c, msg)
		}
		if d, _ := ParamDefFor(k); d.Step != 5 {
			t.Errorf("%s step %v, want 5", k, d.Step)
		}
	}
	for _, bad := range []map[string]float64{{"drain_percent": 0}, {"unlocked_minutes": 241}, {"unlocked_minutes": 1.5}, {"mqtt_lost_minutes": 4}, {"odometer_every_km": 99}, {"odometer_every_km": 1000001}, {"weekly_summary_time": 1440}} {
		if _, msg := p.Merge(bad); msg == "" {
			t.Errorf("accepted %v", bad)
		}
	}
	for _, d := range ParamDefs {
		if !Known(d.Type) || d.Default < d.Min || d.Default > d.Max || d.Step <= 0 {
			t.Errorf("bad definition %+v", d)
		}
		for _, lang := range Languages {
			if l := ParamLabel(d.Key, lang); l == d.Key {
				t.Errorf("%s has no %s label", d.Key, lang)
			}
		}
	}
}

// Types that start off are stored in Switched when turned on; the others in Disabled when off.
func TestDefaultOffTypes(t *testing.T) {
	const noisy = "charge_started_test"
	Catalog = append(Catalog, EventType{Type: noisy, Group: GroupCharging, Tier: TierPro, Off: true})
	t.Cleanup(func() { Catalog = Catalog[:len(Catalog)-1] })

	var s Settings
	if s.Enabled(noisy) || !s.Enabled(TypeChargeFinished) {
		t.Fatal("defaults")
	}
	s.SetEnabled(noisy, true)
	s.SetEnabled(TypeChargeFinished, false)
	if !s.Enabled(noisy) || s.Enabled(TypeChargeFinished) || len(s.Switched) != 1 || len(s.Disabled) != 1 {
		t.Fatalf("%+v", s)
	}
	s.SetEnabled(noisy, false)
	s.SetEnabled(TypeChargeFinished, true)
	if s.Enabled(noisy) || !s.Enabled(TypeChargeFinished) || len(s.Switched)+len(s.Disabled) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestDoorOpen(t *testing.T) {
	run(t, Params{"door_open_minutes": 10}, map[string]any{"state": "online", "is_user_present": false}, []step{
		{0, map[string]any{"trunk_open": true}, nil},
		{9 * time.Minute, nil, nil},
		{10 * time.Minute, map[string]any{"frunk_open": true}, []string{TypeDoorOpen}},
		{30 * time.Minute, nil, nil},
		{31 * time.Minute, map[string]any{"trunk_open": false, "frunk_open": false}, nil},
		{32 * time.Minute, map[string]any{"doors_open": true, "is_user_present": true}, nil}, // someone is in the car
	})
}

func TestBatteryLow(t *testing.T) {
	p := Params{"battery_low_percent": 20, "battery_low_range_km": 60, "drain_percent": 50}
	run(t, p, map[string]any{"state": "asleep", "plugged_in": false}, []step{
		{0, map[string]any{"battery_level": 25, "rated_range_km": 110.0}, nil},
		{time.Hour, map[string]any{"battery_level": 21, "rated_range_km": 55.0}, []string{TypeBatteryLow}}, // range rule
		{2 * time.Hour, map[string]any{"battery_level": 19}, nil},                                          // once per discharge
		{3 * time.Hour, map[string]any{"plugged_in": true, "state": "charging", "charging_state": "Charging"}, nil},
		{4 * time.Hour, map[string]any{"plugged_in": false, "state": "online", "charging_state": "Disconnected", "battery_level": 18}, []string{TypeChargeFinished, TypeBatteryLow}},
	})
	// Already low at the first snapshot: a restart, not news.
	run(t, Params{}, map[string]any{"state": "online", "plugged_in": false}, []step{
		{0, map[string]any{"battery_level": 10}, nil},
		{time.Hour, map[string]any{"battery_level": 9}, nil},
	})
}

func TestCarUpdated(t *testing.T) {
	d := NewDetector()
	if evs := d.Observe(1, map[string]any{"software_version": "2026.38.4 abc"}, t0, nil); len(evs) != 0 {
		t.Fatalf("baseline: %v", evs)
	}
	evs := d.Observe(1, map[string]any{"software_version": "2026.44.1 def"}, t0.Add(time.Hour), nil)
	if len(evs) != 1 || evs[0].Type != TypeCarUpdated || evs[0].Key != "car_updated:1:2026.44.1 def" || evs[0].Data["from"] != "2026.38.4 abc" {
		t.Fatalf("%+v", evs)
	}
	m := Render(evs[0], "", "tr")
	if m.Body != "Tesla yazılımı 2026.38.4 sürümünden 2026.44.1 sürümüne güncellendi." {
		t.Error(m.Body)
	}
}

func TestChargeStartedAndAlmostDone(t *testing.T) {
	run(t, Params{"charge_almost_done_minutes": 15}, map[string]any{"state": "online", "plugged_in": true}, []step{
		{0, map[string]any{"charging_state": "Stopped"}, nil},
		{time.Minute, map[string]any{"charging_state": "Charging", "time_to_full_charge_h": 2.0}, []string{TypeChargeStarted}},
		{time.Hour, map[string]any{"time_to_full_charge_h": 0.25}, []string{TypeChargeAlmostDone}},
		{70 * time.Minute, map[string]any{"time_to_full_charge_h": 0.1}, nil},
	})
	// Charging already at the first snapshot (restart): no "started".
	run(t, Params{}, map[string]any{"charging_state": "Charging", "time_to_full_charge_h": 3.0}, []step{{0, nil, nil}, {time.Minute, nil, nil}})
}

func TestScheduledChargeMissed(t *testing.T) {
	at := t0.Add(time.Hour)
	d := NewDetector()
	f := map[string]any{"state": "asleep", "plugged_in": true, "charging_state": "Stopped", "scheduled_charging_start_time": at}
	p := Params{"scheduled_charge_minutes": 15}
	if evs := d.Observe(1, f, at.Add(10*time.Minute), p); len(evs) != 0 {
		t.Fatalf("early: %v", evs)
	}
	evs := d.Observe(1, f, at.Add(20*time.Minute), p)
	if len(evs) != 1 || evs[0].Type != TypeScheduledChargeMiss || evs[0].Key == "" {
		t.Fatalf("%+v", evs)
	}
	if evs := d.Observe(1, f, at.Add(7*time.Hour), p); len(evs) != 0 {
		t.Fatalf("stale: %v", evs)
	}
	f["charging_state"] = "Charging"
	if evs := d.Observe(2, f, at.Add(20*time.Minute), p); len(evs) != 0 {
		t.Fatalf("charging: %v", evs)
	}
}

func TestPortClimateCabin(t *testing.T) {
	p := Params{"charge_port_open_minutes": 5, "climate_on_minutes": 30, "cabin_hot_celsius": 45}
	run(t, p, map[string]any{"state": "online", "is_user_present": false, "plugged_in": false}, []step{
		{0, map[string]any{"charge_port_door_open": true, "is_climate_on": true, "inside_temp_c": 44.0}, nil},
		{5 * time.Minute, map[string]any{"inside_temp_c": 46.2}, []string{TypeChargePortOpen, TypeCabinHot}},
		{30 * time.Minute, nil, []string{TypeClimateLeftOn}},
		{40 * time.Minute, map[string]any{"inside_temp_c": 43.0}, nil},                      // within hysteresis
		{50 * time.Minute, map[string]any{"inside_temp_c": 41.0}, nil},                      // cooled
		{60 * time.Minute, map[string]any{"inside_temp_c": 45.0}, []string{TypeCabinHot}},   // again
		{70 * time.Minute, map[string]any{"plugged_in": true, "is_climate_on": false}, nil}, // cable in, climate off
	})
}

func TestSentryAndGeofence(t *testing.T) {
	run(t, Params{}, map[string]any{"state": "online"}, []step{
		{0, map[string]any{"sentry_mode": false}, nil}, // geofence not known yet
		{time.Minute, map[string]any{"geofence": "Home"}, nil},
		{2 * time.Minute, map[string]any{"sentry_mode": true}, []string{TypeSentryChanged}},
		{3 * time.Minute, map[string]any{"geofence": nil}, []string{TypeGeofenceLeft}},
		{4 * time.Minute, map[string]any{"geofence": "Work"}, []string{TypeGeofenceEntered}},
		{5 * time.Minute, map[string]any{"geofence": "Gym"}, []string{TypeGeofenceLeft, TypeGeofenceEntered}},
	})
}

func TestUnhealthyOdometerDrive(t *testing.T) {
	p := Params{"odometer_every_km": 10000, "drain_percent": 50}
	run(t, p, map[string]any{"state": "online", "healthy": true, "odometer_km": 19990.0, "battery_level": 80}, []step{
		{0, nil, nil},
		{time.Minute, map[string]any{"healthy": false}, nil},
		{11 * time.Minute, nil, []string{TypeTeslaMateUnhealthy}},
		{12 * time.Minute, map[string]any{"healthy": true, "state": "driving"}, nil},
		{30 * time.Minute, map[string]any{"odometer_km": 20004.0}, []string{TypeOdometerMilestone}},
		{40 * time.Minute, map[string]any{"odometer_km": 20025.5, "battery_level": 76, "state": "online"}, []string{TypeDriveSummary}},
		{50 * time.Minute, map[string]any{"odometer_km": 20025.6}, nil},
	})
	// A new step re-bases instead of reporting.
	d := NewDetector()
	d.Observe(1, map[string]any{"odometer_km": 25000.0}, t0, Params{"odometer_every_km": 10000})
	if evs := d.Observe(1, map[string]any{"odometer_km": 25001.0}, t0.Add(time.Minute), Params{"odometer_every_km": 5000}); len(evs) != 0 {
		t.Errorf("re-base: %v", evs)
	}
}

// A drive summary carries the average speed and the rated range used (for the engine's energy).
func TestDriveSummaryData(t *testing.T) {
	d := NewDetector()
	d.Observe(1, map[string]any{"state": "online", "odometer_km": 1000.0, "battery_level": 80, "rated_range_km": 400.0}, t0, Params{})
	d.Observe(1, map[string]any{"state": "driving", "odometer_km": 1000.0, "battery_level": 80, "rated_range_km": 400.0}, t0.Add(time.Minute), Params{})
	evs := d.Observe(1, map[string]any{"state": "online", "odometer_km": 1026.0, "battery_level": 74, "rated_range_km": 370.0}, t0.Add(31*time.Minute), Params{})
	if len(evs) != 1 || evs[0].Type != TypeDriveSummary {
		t.Fatalf("events %v", evs)
	}
	got := evs[0].Data
	if got["avg_speed_kmh"] != 52 || got[ratedRangeUsedKey] != 30.0 || got["battery_used_percent"] != 6 || got["minutes"] != 30 {
		t.Fatalf("data %v", got)
	}
}
