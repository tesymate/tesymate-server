package notify

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"
)

// iOS Live Activity: the lock screen and Dynamic Island card of a running charge or drive.
//
// iOS draws a Live Activity straight from the push payload: no app code runs to decrypt it. So,
// unlike every other relay event, these updates are NOT end-to-end encrypted: the relay and Apple
// see the values. They go only to iPhones whose owner turned the Live Activity on in the app,
// after a notice saying exactly that; the app then declares CapLiveActivity when pairing, and
// pairs again without it when the owner turns it off. The values are the ones the Android ongoing
// notification shows, minus anything that names a person, a car or a place: no car name, no
// destination, no position (docs/notifications.md, "Live Activity (iOS)").

// CapLiveActivity is the device capability for the iOS Live Activity (the owner's consent).
const CapLiveActivity = "live_activity"

// TypeLiveActivity is the relay event type of Live Activity pushes. The relay reads the
// live_activity part of each message instead of a ciphertext.
const TypeLiveActivity = "live_activity"

// Live Activity push events. "start" is sent once per session: the relay starts a new activity
// with the phone's push-to-start token only then, so an activity the owner dismissed is not
// brought back by the next refresh. "update" goes to a running activity only; "end" ends it.
const (
	LiveActivityStart  = "start"
	LiveActivityUpdate = "update"
	LiveActivityEnd    = "end"
)

// How long a Live Activity shows its values before iOS marks them stale, and how long the last
// state stays on the lock screen after the session ends.
const (
	liveActivityChargeStale = 10 * time.Minute // refreshed every 2 minutes
	liveActivityDriveStale  = 3 * time.Minute  // refreshed every 30 seconds
	liveActivityDismissIn   = 10 * time.Minute
)

// LiveActivityPush is the plain-text part of a Live Activity message. The relay turns it into an
// APNs "liveactivity" push (tesymate-relay docs/relay.md, "Live Activity").
type LiveActivityPush struct {
	Event string `json:"event"`
	// Key names the activity among this server's: the car ID. One car has one activity, which
	// a charge and the drive after it share.
	Key          string         `json:"key"`
	ContentState map[string]any `json:"content_state"`
	// Attributes are fixed for the activity's life; only a start uses them (the relay adds the
	// server ID, so the app can tell two servers' car 1 apart).
	Attributes map[string]any `json:"attributes,omitempty"`
	// Alert is shown when a start creates the activity; nothing else alerts.
	Alert         *LiveActivityAlert `json:"alert,omitempty"`
	StaleDate     int64              `json:"stale_date,omitempty"`     // Unix seconds
	DismissalDate int64              `json:"dismissal_date,omitempty"` // Unix seconds, end only
}

// LiveActivityAlert is the text of the start alert, in the owner's language.
type LiveActivityAlert struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// liveActivityState is the activity's content: the values the Android notification shows, as
// numbers and times, never text. The app's widget writes the words in the app's language. Times
// are Unix seconds (iOS decodes dates in its own epoch, so the card converts them).
func liveActivityState(d map[string]any, now time.Time) map[string]any {
	out := map[string]any{"kind": d["kind"]}
	if v, ok := num(d["started_at"]); ok {
		out["started_at"] = int64(v)
	}
	whole := func(src, dst string) {
		if v, ok := num(d[src]); ok {
			out[dst] = int(math.Round(v))
		}
	}
	tenth := func(src, dst string) {
		if v, ok := num(d[src]); ok {
			out[dst] = roundTo(v, 1)
		}
	}
	whole("battery_level", "battery_level")
	switch d["kind"] {
	case LiveCharge:
		whole("charge_limit_soc", "charge_limit_soc")
		tenth("charger_power_kw", "charger_power_kw")
		tenth("charge_energy_added_kwh", "charge_energy_added_kwh")
		if h, ok := num(d["time_to_full_charge_h"]); ok && h > 0 {
			out["finish_at"] = now.Add(time.Duration(h * float64(time.Hour))).Unix()
		}
	case LiveDrive:
		tenth("distance_km", "distance_km")
		whole("avg_speed_kmh", "avg_speed_kmh")
		whole("rated_range_km", "rated_range_km")
		tenth("distance_to_arrival_km", "distance_to_arrival_km")
		whole("energy_at_arrival_percent", "energy_at_arrival_percent")
		whole("traffic_delay_min", "traffic_delay_min")
		if m, ok := num(d["minutes_to_arrival"]); ok {
			out["arrive_at"] = now.Add(time.Duration(m * float64(time.Minute))).Unix()
		}
		// The destination is a place: it never leaves the server unencrypted.
	}
	return out
}

// sendLiveActivity sends one Live Activity push to the consenting iPhones. data is liveData's
// map (nil for an end without a last state); results only matter when the phone is gone.
func (e *Engine) sendLiveActivity(ctx context.Context, carID int32, event string, data map[string]any, st Settings, now time.Time) {
	var targets []Device
	for _, d := range e.devices(ctx) {
		if d.Platform == "ios" && slices.Contains(d.Capabilities, CapLiveActivity) {
			targets = append(targets, d)
		}
	}
	if len(targets) == 0 {
		return
	}
	state := liveActivityState(data, now)
	// Values stay in km; the card converts them when TeslaMate is set to miles.
	if e.units(ctx).Length == "mi" {
		state["length_unit"] = "mi"
	}
	push := LiveActivityPush{Event: event, Key: fmt.Sprint(carID), ContentState: state}
	stale := liveActivityChargeStale
	if state["kind"] == LiveDrive {
		stale = liveActivityDriveStale
	}
	ttl := liveTTL
	switch event {
	case LiveActivityStart:
		push.Attributes = map[string]any{"car_id": carID}
		m := RenderLive(data, "", st.Language, st.Location(), now)
		push.Alert = &LiveActivityAlert{Title: "Tesymate", Body: m.Title}
		push.StaleDate = now.Add(stale).Unix()
	case LiveActivityUpdate:
		push.StaleDate = now.Add(stale).Unix()
	case LiveActivityEnd:
		state["ended"] = true
		push.DismissalDate = now.Add(liveActivityDismissIn).Unix()
		ttl = liveEndTTL
	}
	msgs := make([]RelayMessage, 0, len(targets))
	for _, d := range targets {
		msgs = append(msgs, RelayMessage{DeviceHandle: d.Handle, LiveActivity: &push})
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	results, err := e.Relay.SendWith(sctx, newID(), TypeLiveActivity, msgs, SendOptions{CollapseKey: fmt.Sprintf("la-%d", carID), TTL: ttl})
	if err != nil {
		e.Log.Warn("notifications: live activity", "err", err)
		return
	}
	for _, r := range results {
		// Only a phone that is gone is acted on. Any other result (no activity running, an
		// older relay that does not know the type) must not mark the phone as failing: its
		// ordinary notifications may be fine.
		if r.Status == ResultUnregistered || r.Status == ResultNotLinked {
			if err := e.Store.DeleteDevice(ctx, r.DeviceHandle); err != nil {
				e.Log.Warn("notifications: forgetting device", "err", err)
			}
		}
	}
}
