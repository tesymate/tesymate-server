package live

import (
	"reflect"
	"testing"
	"time"
)

func TestHandleMessageAndSubscribe(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe(1)
	defer cancel()

	h.HandleMessage("teslamate/cars/1/battery_level", "81")
	h.HandleMessage("teslamate/cars/1/battery_level", "81") // unchanged: no patch
	h.HandleMessage("teslamate/cars/1/latitude", "41.0")
	h.HandleMessage("teslamate/cars/1/longitude", "29.0")
	h.HandleMessage("teslamate/home/cars/1/locked", "true") // namespaced topic
	h.HandleMessage("teslamate/cars/2/battery_level", "50") // other car
	h.HandleMessage("teslamate/cars/1/unknown_topic", "x")
	h.HandleMessage("teslamate/cars/1/speed", "not-a-number")

	want := []string{"battery_level", "location", "locked"}
	for _, key := range want {
		select {
		case p := <-ch:
			if _, ok := p[key]; !ok {
				t.Fatalf("expected patch with %q, got %v", key, p)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for %q", key)
		}
	}
	select {
	case p := <-ch:
		t.Fatalf("unexpected extra patch %v", p)
	default:
	}

	snap, ok := h.Snapshot(1)
	if !ok || snap["battery_level"] != 81 || snap["locked"] != true || snap["source"] != "mqtt" {
		t.Fatalf("bad snapshot %v", snap)
	}
	if _, ok := snap["latitude"]; ok {
		t.Fatal("raw latitude should be folded into location")
	}
}

func TestEmptyPayloadClearsValue(t *testing.T) {
	h := NewHub()
	h.HandleMessage("teslamate/cars/1/geofence", "Home")
	h.HandleMessage("teslamate/cars/1/geofence", "")
	snap, _ := h.Snapshot(1)
	if v, ok := snap["geofence"]; !ok || v != nil {
		t.Fatalf("expected geofence cleared to nil, got %v", v)
	}
}

func TestEmptyPayloadKeepsChargeLimit(t *testing.T) {
	h := NewHub()
	h.HandleMessage("teslamate/cars/1/charge_limit_soc", "80")
	h.HandleMessage("teslamate/cars/1/charge_limit_soc", "")
	if snap, _ := h.Snapshot(1); snap["charge_limit_soc"] != 80 {
		t.Fatalf("expected the last charge limit kept, got %v", snap["charge_limit_soc"])
	}
	h.HandleMessage("teslamate/cars/1/charge_limit_soc", "90")
	if snap, _ := h.Snapshot(1); snap["charge_limit_soc"] != 90 {
		t.Fatalf("expected the new charge limit, got %v", snap["charge_limit_soc"])
	}
}

func TestLocationAndRouteJSON(t *testing.T) {
	h := NewHub()
	h.HandleMessage("teslamate/cars/1/location", `{"latitude":39.96,"longitude":32.95}`)
	h.HandleMessage("teslamate/cars/1/location", `{"latitude":39.96,"longitude":32.95}`) // same map: no panic, no change
	h.HandleMessage("teslamate/cars/1/active_route",
		`{"destination":"Home","energy_at_arrival":62.5,"miles_to_arrival":10,"minutes_to_arrival":14.2,"traffic_minutes_delay":1,"location":{"latitude":39.9,"longitude":32.8},"error":null}`)

	snap, _ := h.Snapshot(1)
	loc, ok := snap["location"].(map[string]float64)
	if !ok || loc["latitude"] != 39.96 {
		t.Fatalf("location = %v", snap["location"])
	}
	r, ok := snap["active_route"].(map[string]any)
	if !ok || r["destination"] != "Home" {
		t.Fatalf("active_route = %v", snap["active_route"])
	}
	if km := r["distance_to_arrival_km"].(float64); km < 16.09 || km > 16.10 {
		t.Errorf("distance_to_arrival_km = %v, want 16.09", km)
	}

	h.HandleMessage("teslamate/cars/1/active_route", `{"error":"No active route available"}`)
	snap, _ = h.Snapshot(1)
	if v, ok := snap["active_route"]; !ok || v != nil {
		t.Errorf("route should clear to nil, got %v", v)
	}
	h.HandleMessage("teslamate/cars/1/location", `not json`) // ignored
	if snap, _ = h.Snapshot(1); snap["location"] == nil {
		t.Error("invalid location payload must not clear the value")
	}
}

func TestGroupedFields(t *testing.T) {
	h := NewHub()
	h.HandleMessage("teslamate/cars/1/driver_front_door_open", "true")
	h.HandleMessage("teslamate/cars/1/passenger_rear_window_open", "false")
	h.HandleMessage("teslamate/cars/1/tpms_pressure_fl", "2.9")
	h.HandleMessage("teslamate/cars/1/tpms_soft_warning_rr", "true")
	snap, _ := h.Snapshot(1)
	if d := snap["doors"].(map[string]any); d["driver_front"] != true {
		t.Errorf("doors = %v", d)
	}
	if w := snap["windows"].(map[string]any); w["passenger_rear"] != false {
		t.Errorf("windows = %v", w)
	}
	if p := snap["tpms_bar"].(map[string]any); p["fl"] != 2.9 {
		t.Errorf("tpms_bar = %v", p)
	}
	if s := snap["tpms_soft_warning"].(map[string]any); s["rr"] != true {
		t.Errorf("tpms_soft_warning = %v", s)
	}
}

// fakeClock lets session tests control time.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func TestDriveSession(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)}
	h := NewHub()
	h.now = clk.now
	ch, cancel := h.Subscribe(1)
	defer cancel()

	h.HandleMessage("teslamate/cars/1/battery_level", "60")
	h.HandleMessage("teslamate/cars/1/outside_temp", "-3.5")
	h.HandleMessage("teslamate/cars/1/shift_state", "D")
	h.HandleMessage("teslamate/cars/1/speed", "30")
	clk.add(300 * time.Millisecond)
	h.HandleMessage("teslamate/cars/1/speed", "31") // within SampleInterval: no sample
	clk.add(time.Second)
	h.HandleMessage("teslamate/cars/1/location", `{"latitude":1,"longitude":2}`)

	snap, _ := h.Snapshot(1)
	s := snap["session"].(*Session)
	if s.Type != "drive" || len(s.Samples) != 2 {
		t.Fatalf("session = %+v", s)
	}
	last := s.Samples[1]
	if *last.SpeedKmh != 31 || *last.Lat != 1 || *last.BatteryLevel != 60 || last.ChargerPowerKw != nil {
		t.Errorf("last sample = %+v", last)
	}
	if last.OutsideTempC == nil || *last.OutsideTempC != -3.5 || last.InsideTempC != nil {
		t.Errorf("sample temperatures = %v, %v, want none inside and -3.5 outside", last.InsideTempC, last.OutsideTempC)
	}

	var sawStart, samples int
	for len(ch) > 0 {
		p := <-ch
		if v, ok := p["session"]; ok && v != nil {
			sawStart++
		}
		if _, ok := p["session_sample"]; ok {
			samples++
		}
	}
	if sawStart != 1 || samples != 2 {
		t.Errorf("patches: session start %d, samples %d", sawStart, samples)
	}

	h.HandleMessage("teslamate/cars/1/shift_state", "P")
	snap, _ = h.Snapshot(1)
	if snap["session"].(*Session) != nil {
		t.Error("session should end when parked")
	}
}

func TestChargeSessionAndDecimation(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)}
	h := NewHub()
	h.now = clk.now
	h.HandleMessage("teslamate/cars/1/charging_state", "Charging")
	for i := range maxSamples + 1 {
		clk.add(time.Second)
		h.Set(1, "charger_power_kw", float64(i))
	}
	snap, _ := h.Snapshot(1)
	s := snap["session"].(*Session)
	if s.Type != "charge" {
		t.Fatalf("type = %q", s.Type)
	}
	if n := len(s.Samples); n > maxSamples/2+2 || n < maxSamples/2 {
		t.Errorf("after overflow got %d samples, want about %d", n, maxSamples/2)
	}
	if first := *s.Samples[0].ChargerPowerKw; first != 0 {
		t.Errorf("decimation must keep the session start, first = %v", first)
	}
	if last := *s.Samples[len(s.Samples)-1].ChargerPowerKw; last != float64(maxSamples) {
		t.Errorf("decimation must keep the newest sample, last = %v", last)
	}

	h.HandleMessage("teslamate/cars/1/charging_state", "Complete")
	if snap, _ = h.Snapshot(1); snap["session"].(*Session) != nil {
		t.Error("session should end when charging completes")
	}
}

func TestPersistRestore(t *testing.T) {
	h := NewHub()
	h.Set(1, "locked", true)
	h.Set(1, "shift_state", "D") // volatile: never persisted
	h.Set(1, "doors.driver_front", false)

	got := h.Persisted()
	want := map[string]any{"locked": true, "doors": map[string]any{"driver_front": false}}
	if !reflect.DeepEqual(got[1], want) {
		t.Fatalf("persisted = %v, want %v", got[1], want)
	}
	if again := h.Persisted(); len(again) != 0 {
		t.Fatalf("clean hub persisted again: %v", again)
	}
	h.Set(1, "speed_kmh", 50)
	if again := h.Persisted(); len(again) != 0 {
		t.Fatalf("volatile change marked dirty: %v", again)
	}

	// A fresh hub: MQTT already delivered locked=false, so the saved true must not win.
	h2 := NewHub()
	h2.Set(1, "locked", false)
	h2.Restore(1, map[string]any{"locked": true, "sentry_mode": true, "shift_state": "D"})
	snap, _ := h2.Snapshot(1)
	if snap["locked"] != false || snap["sentry_mode"] != true {
		t.Fatalf("restore merged wrong: %v", snap)
	}
	if _, ok := snap["shift_state"]; ok {
		t.Fatal("restore accepted a volatile field")
	}
}

func TestHeartbeat(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)}
	h := NewHub()
	h.now = clk.now

	if seen, healthy := h.Heartbeat(1); !seen.IsZero() || healthy != nil {
		t.Fatalf("empty hub: %v %v", seen, healthy)
	}
	// Retained values replayed on subscribe set state but are no sign of life.
	h.HandleMQTT("teslamate/cars/1/healthy", "true", true)
	if seen, healthy := h.Heartbeat(1); !seen.IsZero() || healthy == nil || !*healthy {
		t.Fatalf("after retained: %v %v", seen, healthy)
	}
	clk.add(time.Minute)
	// An unchanged live value still counts: TeslaMate republishes healthy on every poll.
	h.HandleMQTT("teslamate/cars/1/healthy", "true", false)
	if seen, _ := h.Heartbeat(1); !seen.Equal(clk.t) {
		t.Fatalf("seen = %v, want %v", seen, clk.t)
	}
	h.HandleMQTT("teslamate/cars/2/healthy", "false", false)
	if _, healthy := h.Heartbeat(2); healthy == nil || *healthy {
		t.Fatalf("car 2 healthy = %v", healthy)
	}
	// Topics outside cars/<id>/ are ignored.
	h.HandleMQTT("teslamate/cars/x/healthy", "true", false)
	if _, ok := h.cars[0]; ok {
		t.Fatal("bad id created a car")
	}
}
