// Package live keeps the latest per-car state from TeslaMate's MQTT topics and
// fans changes out to subscribers (SSE clients, and later the push relay).
package live

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// Patch is a set of changed CarState fields, keyed by their JSON name.
//
// Two keys are not CarState fields but session events:
//   - "session": a session started (full Session) or ended (nil)
//   - "session_sample": one Sample that clients append to session.samples
type Patch map[string]any

const (
	// SampleInterval is the minimum time between two session samples.
	SampleInterval = time.Second
	// maxSamples bounds memory per car. When full, every second sample is dropped, so a long
	// session keeps its full extent at a coarser resolution instead of losing its start.
	maxSamples = 3600
)

// Session is the in-memory history of the current drive or charge, so a screen opened midway
// can draw the trail or power curve immediately.
type Session struct {
	Type      string    `json:"type"` // "drive" or "charge"
	StartedAt time.Time `json:"started_at"`
	Samples   []Sample  `json:"samples"`
}

// Sample is one point of a session. Drive sessions fill the position, motion and temperature
// fields,
// charge sessions the charger fields; both carry battery level.
type Sample struct {
	T               time.Time `json:"t"`
	Lat             *float64  `json:"lat,omitempty"`
	Lng             *float64  `json:"lng,omitempty"`
	SpeedKmh        *int      `json:"speed_kmh,omitempty"`
	PowerKw         *float64  `json:"power_kw,omitempty"`
	ElevationM      *int      `json:"elevation_m,omitempty"`
	BatteryLevel    *int      `json:"battery_level,omitempty"`
	RatedRangeKm    *float64  `json:"rated_range_km,omitempty"`
	InsideTempC     *float64  `json:"inside_temp_c,omitempty"`
	OutsideTempC    *float64  `json:"outside_temp_c,omitempty"`
	ChargerPowerKw  *float64  `json:"charger_power_kw,omitempty"`
	ChargerVoltageV *int      `json:"charger_voltage_v,omitempty"`
	ChargerCurrentA *int      `json:"charger_current_a,omitempty"`
	EnergyAddedKwh  *float64  `json:"charge_energy_added_kwh,omitempty"`
}

// Fields that trigger a new sample while a session of that type is active.
var sampleTriggers = map[string][]string{
	"drive":  {"location", "speed_kmh", "power_kw", "elevation_m"},
	"charge": {"charger_power_kw", "battery_level", "charger_voltage_v", "charger_current_a", "charge_energy_added_kwh"},
}

type carState struct {
	fields     map[string]any
	updatedAt  time.Time
	lat, lng   *float64
	session    *Session
	lastSample time.Time
	dirty      bool // a persisted field changed since the last save
	// seenAt is when TeslaMate last published a live (not retained) message for this car,
	// whether or not a value changed. It shows that TeslaMate is running (see Heartbeat).
	seenAt time.Time
}

type Hub struct {
	mu   sync.RWMutex
	cars map[int32]*carState
	subs map[int32]map[chan Patch]struct{}
	now  func() time.Time
}

func NewHub() *Hub {
	return &Hub{cars: map[int32]*carState{}, subs: map[int32]map[chan Patch]struct{}{}, now: time.Now}
}

// Snapshot returns the full known state, or false if nothing was received yet.
func (h *Hub) Snapshot(carID int32) (map[string]any, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cs, ok := h.cars[carID]
	if !ok {
		return nil, false
	}
	out := maps.Clone(cs.fields)
	effectiveUpdateProgress(cs.fields, out)
	out["car_id"] = carID
	out["source"] = "mqtt"
	out["updated_at"] = cs.updatedAt.UTC()
	out["session"] = cs.session.clone()
	return out, true
}

// Snapshots returns the raw fields of every known car (the effective update progress applied),
// for the notification engine. Unlike Snapshot it adds no metadata.
func (h *Hub) Snapshots() map[int32]map[string]any {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[int32]map[string]any, len(h.cars))
	for id, cs := range h.cars {
		f := maps.Clone(cs.fields)
		effectiveUpdateProgress(cs.fields, f)
		out[id] = f
	}
	return out
}

func (s *Session) clone() *Session {
	if s == nil {
		return nil
	}
	c := *s
	c.Samples = slices.Clone(s.Samples)
	if c.Samples == nil {
		c.Samples = []Sample{}
	}
	return &c
}

// Seen records that TeslaMate published a live message for the car.
func (h *Hub) Seen(carID int32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs, ok := h.cars[carID]
	if !ok {
		cs = &carState{fields: map[string]any{}}
		h.cars[carID] = cs
	}
	cs.seenAt = h.now()
}

// Heartbeat returns when TeslaMate last published a live message for the car (zero if never
// since this server started) and the last `healthy` value it published (nil if unknown).
// TeslaMate 2.1 and newer publish `healthy` unretained on every poll, about every 30 seconds
// even while the car sleeps, so a recent heartbeat means TeslaMate is running.
func (h *Hub) Heartbeat(carID int32) (time.Time, *bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cs, ok := h.cars[carID]
	if !ok {
		return time.Time{}, nil
	}
	return cs.seenAt, ptrOf[bool](cs.fields["healthy"])
}

// Set records one field; subscribers are notified only if the value changed.
func (h *Hub) Set(carID int32, key string, value any) {
	h.mu.Lock()
	cs, ok := h.cars[carID]
	if !ok {
		cs = &carState{fields: map[string]any{}}
		h.cars[carID] = cs
	}

	patch := Patch{}
	changed := key
	switch {
	case key == "latitude" || key == "longitude":
		changed = "location"
		h.setLegacyCoordinate(cs, key, value, patch)
	case strings.Contains(key, "."):
		group, member, _ := strings.Cut(key, ".")
		changed = group
		obj, _ := cs.fields[group].(map[string]any)
		if old, ok := obj[member]; !ok || !reflect.DeepEqual(old, value) {
			obj = maps.Clone(obj)
			if obj == nil {
				obj = map[string]any{}
			}
			obj[member] = value
			cs.fields[group] = obj
			patch[group] = obj
		}
	default:
		// DeepEqual: location and active_route are maps, which cannot be compared with !=.
		if old, ok := cs.fields[key]; !ok || !reflect.DeepEqual(old, value) {
			cs.fields[key] = value
			patch[key] = value
		}
	}

	if len(patch) > 0 {
		if updateKeys[changed] {
			// update_available or the car state can turn the progress fields on or off.
			effectiveUpdateProgress(cs.fields, patch)
		}
		if persistedKeys[changed] {
			cs.dirty = true
		}
		now := h.now()
		h.updateSession(cs, changed, now, patch)
		cs.updatedAt = now
		patch["updated_at"] = now.UTC()
	}
	if len(patch) == 0 {
		h.mu.Unlock()
		return
	}
	subs := make([]chan Patch, 0, len(h.subs[carID]))
	for ch := range h.subs[carID] {
		subs = append(subs, ch)
	}
	h.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- patch:
		default: // slow consumer: drop; it will get a fresh snapshot on reconnect
		}
	}
}

// setLegacyCoordinate folds the deprecated latitude/longitude topics into location, for
// TeslaMate versions that do not publish the location topic yet.
func (h *Hub) setLegacyCoordinate(cs *carState, key string, value any, patch Patch) {
	f, ok := value.(float64)
	if !ok {
		return
	}
	if key == "latitude" {
		cs.lat = &f
	} else {
		cs.lng = &f
	}
	if cs.lat == nil || cs.lng == nil {
		return
	}
	loc := map[string]float64{"latitude": *cs.lat, "longitude": *cs.lng}
	if old, ok := cs.fields["location"]; !ok || !reflect.DeepEqual(old, loc) {
		cs.fields["location"] = loc
		patch["location"] = loc
	}
}

// updateSession starts or ends sessions from shift_state and charging_state, and appends a
// sample when a relevant field changed. Called with h.mu held.
func (h *Hub) updateSession(cs *carState, changed string, now time.Time, patch Patch) {
	want := ""
	if s, _ := cs.fields["shift_state"].(string); s == "D" || s == "R" || s == "N" {
		want = "drive"
	} else if c, _ := cs.fields["charging_state"].(string); c == "Charging" || c == "Starting" {
		want = "charge"
	}

	current := ""
	if cs.session != nil {
		current = cs.session.Type
	}
	if want != current {
		if want == "" {
			cs.session = nil
			patch["session"] = nil
			return
		}
		cs.session = &Session{Type: want, StartedAt: now.UTC(), Samples: []Sample{}}
		cs.lastSample = time.Time{}
		patch["session"] = cs.session.clone()
	}
	if cs.session == nil || !slices.Contains(sampleTriggers[cs.session.Type], changed) {
		return
	}
	if now.Sub(cs.lastSample) < SampleInterval {
		return
	}
	s := cs.sample(now)
	cs.session.Samples = append(cs.session.Samples, s)
	if len(cs.session.Samples) > maxSamples {
		cs.session.Samples = decimate(cs.session.Samples)
	}
	cs.lastSample = now
	patch["session_sample"] = s
}

func (cs *carState) sample(now time.Time) Sample {
	s := Sample{
		T:            now.UTC(),
		BatteryLevel: ptrOf[int](cs.fields["battery_level"]),
		RatedRangeKm: ptrOf[float64](cs.fields["rated_range_km"]),
	}
	if cs.session.Type == "drive" {
		if loc, ok := cs.fields["location"].(map[string]float64); ok {
			lat, lng := loc["latitude"], loc["longitude"]
			s.Lat, s.Lng = &lat, &lng
		}
		s.SpeedKmh = ptrOf[int](cs.fields["speed_kmh"])
		s.PowerKw = ptrOf[float64](cs.fields["power_kw"])
		s.ElevationM = ptrOf[int](cs.fields["elevation_m"])
		s.InsideTempC = ptrOf[float64](cs.fields["inside_temp_c"])
		s.OutsideTempC = ptrOf[float64](cs.fields["outside_temp_c"])
	} else {
		s.ChargerPowerKw = ptrOf[float64](cs.fields["charger_power_kw"])
		s.ChargerVoltageV = ptrOf[int](cs.fields["charger_voltage_v"])
		s.ChargerCurrentA = ptrOf[int](cs.fields["charger_current_a"])
		s.EnergyAddedKwh = ptrOf[float64](cs.fields["charge_energy_added_kwh"])
	}
	return s
}

func ptrOf[T any](v any) *T {
	if t, ok := v.(T); ok {
		return &t
	}
	return nil
}

// decimate keeps every second sample plus the newest one.
func decimate(in []Sample) []Sample {
	out := make([]Sample, 0, len(in)/2+1)
	for i := 0; i < len(in); i += 2 {
		out = append(out, in[i])
	}
	if last := in[len(in)-1]; out[len(out)-1].T != last.T {
		out = append(out, last)
	}
	return out
}

// Subscribe returns a channel of patches for one car and a cancel func.
func (h *Hub) Subscribe(carID int32) (<-chan Patch, func()) {
	ch := make(chan Patch, 64)
	h.mu.Lock()
	if h.subs[carID] == nil {
		h.subs[carID] = map[chan Patch]struct{}{}
	}
	h.subs[carID][ch] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs[carID], ch)
			h.mu.Unlock()
		})
	}
}
