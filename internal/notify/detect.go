package notify

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Detector derives events from successive snapshots of a car's live state (the JSON-named
// fields of live.Hub). It is fed the full snapshot every few seconds, so timed rules (left
// unlocked for 10 minutes) and transitions (charging → complete) share one code path, and
// re-observing an unchanged snapshot never fires twice.
//
// The first snapshot of a car is a baseline: nothing that is already true at that moment is
// reported as a transition, so a server restart does not repeat old charging events.
type Detector struct {
	mu   sync.Mutex
	cars map[int32]*carTrack
}

func NewDetector() *Detector { return &Detector{cars: map[int32]*carTrack{}} }

type carTrack struct {
	charging string // last charging_state

	dcSession bool // the current or last charging session was DC fast charging
	idleSince time.Time
	idleSent  bool

	unlockedSince time.Time
	unlockedSent  bool
	windowSince   time.Time
	windowSent    bool
	doorSince     time.Time
	doorSent      bool

	lowSent bool   // battery_low reported for the current discharge
	version string // last software_version

	almostSent   bool // charge_almost_done reported for the current session
	portSince    time.Time
	portSent     bool
	climateSince time.Time
	climateSent  bool
	hotSent      bool
	geofence     *string // last geofence ("" outside any), nil until known
	sentry       *bool

	unhealthySince time.Time
	unhealthySent  bool
	odoStep        float64 // odometer_every_km the milestone index was taken with
	odoIndex       int     // milestones passed (odometer / step), -1 until known
	drive          *driveStart

	tpmsWarn map[string]bool // wheels whose warning was already reported
	tpmsLow  map[string]bool // wheels already reported below the owner's threshold
	// tpmsBar holds the wheels whose pressure has been seen since the server started. The first
	// reading is a baseline: tpms_bar is not persisted, so it may arrive after the first
	// snapshot, and a tire already low before a restart is not news (the daily summary has it).
	tpmsBar map[string]bool

	drainKnown bool
	drainLevel int // battery level at the start of the current parking window
	drainSince time.Time
	drainSent  bool
}

var wheels = []string{"fl", "fr", "rl", "rr"}

// tireHysteresisBar keeps a wheel hovering at the threshold from alerting over and over.
const tireHysteresisBar = 0.1

// driveStart is where a drive began, for its summary.
type driveStart struct {
	at       time.Time
	odometer float64
	level    float64
	rangeKm  float64 // rated range at the start, for the energy used
}

// ratedRangeUsedKey carries a drive's rated range used from the detector to the engine, which
// replaces it with energy_used_kwh; it never leaves the server.
const ratedRangeUsedKey = "rated_range_used_km"

// minDriveKm leaves out moving the car in the driveway.
const minDriveKm = 1.0

// unhealthyFor is how long TeslaMate must report the car unhealthy before it is news.
const unhealthyFor = 10 * time.Minute

// scheduleStale: a scheduled start this long ago is yesterday's, not a missed one.
const scheduleStale = 6 * time.Hour

// cabinHysteresis keeps a cabin hovering at the threshold from alerting over and over.
const cabinHysteresis = 3.0

// timed tracks a condition that must hold for d before it fires, once per episode. It returns
// whether to fire now and how many minutes the condition has held.
func timed(since *time.Time, sent *bool, cond bool, now time.Time, d time.Duration) (bool, int) {
	if !cond {
		*since, *sent = time.Time{}, false
		return false, 0
	}
	if since.IsZero() {
		*since = now
	}
	if *sent || now.Sub(*since) < d {
		return false, 0
	}
	*sent = true
	return true, int(now.Sub(*since).Minutes())
}

// Margins before battery_low can fire again without plugging in.
const (
	lowHysteresisPercent = 2
	lowHysteresisKm      = 10
)

// dcMinKW tells DC fast charging from AC: no AC charger in a Tesla goes above 22 kW, and a
// DC session passes this at least once before it tapers.
const dcMinKW = 25

// drainWindow is how far back a battery drop counts as "unusual" (drain_percent per day).
const drainWindow = 24 * time.Hour

// Observe compares the snapshot with the previous one for the car and returns new events.
func (d *Detector) Observe(carID int32, f map[string]any, now time.Time, p Params) []Event {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, seen := d.cars[carID]
	if !seen {
		t = &carTrack{tpmsWarn: map[string]bool{}, tpmsLow: map[string]bool{}, tpmsBar: map[string]bool{}, odoIndex: -1}
		d.cars[carID] = t
	}
	var out []Event
	emit := func(typ string, data map[string]any, key string) {
		out = append(out, Event{Type: typ, CarID: carID, Time: now, Data: data, Key: key})
	}

	// Charging: a session ends when charging_state leaves Charging.
	cs, _ := f["charging_state"].(string)
	if seen && cs == "Charging" && t.charging != "" && t.charging != "Charging" {
		emit(TypeChargeStarted, pick(f, "battery_level", "charge_limit_soc"), "")
	}
	// Almost done: the car's own estimate to the limit, once per session.
	if cs == "Charging" {
		if h, ok := num(f["time_to_full_charge_h"]); ok && h > 0 && !t.almostSent && h*60 <= p.Get("charge_almost_done_minutes") {
			t.almostSent = true
			data := pick(f, "battery_level", "charge_limit_soc")
			data["minutes"] = int(h*60 + 0.5)
			emit(TypeChargeAlmostDone, data, "")
		}
	} else if cs != "" {
		t.almostSent = false
	}
	// Scheduled charging did not start: plugged in, the start passed by the threshold (but not
	// hours ago: a stale schedule), and the car is not charging. Once per scheduled start.
	if at, ok := f["scheduled_charging_start_time"].(time.Time); ok && !at.IsZero() && f["plugged_in"] == true &&
		cs != "Charging" && cs != "Starting" && cs != "Complete" {
		late := now.Sub(at)
		if late >= p.Minutes("scheduled_charge_minutes") && late < scheduleStale {
			emit(TypeScheduledChargeMiss, map[string]any{"scheduled_at": at.Format(time.RFC3339), "minutes": int(late.Minutes())},
				fmt.Sprintf("scheduled_charge_missed:%d:%d", carID, at.Unix()))
		}
	}
	if seen && t.charging == "Charging" && cs != "" && cs != "Charging" {
		data := pick(f, "battery_level", "charge_limit_soc", "charge_energy_added_kwh", "rated_range_km")
		switch cs {
		case "Complete":
			emit(TypeChargeLimitReached, data, "")
		case "NoPower":
			emit(TypeChargeInterrupted, data, "")
		case "Stopped", "Disconnected":
			emit(TypeChargeFinished, data, "")
		}
	}
	if cs != "" {
		t.charging = cs
	}

	// DC charging ended but the car is still plugged in: Supercharger idle fees.
	switch {
	case cs == "Charging" || cs == "Starting":
		if power, _ := num(f["charger_power_kw"]); power >= dcMinKW {
			t.dcSession = true
		}
		t.idleSince, t.idleSent = time.Time{}, false
	case f["plugged_in"] == false || cs == "Disconnected":
		t.dcSession, t.idleSince, t.idleSent = false, time.Time{}, false
	case t.dcSession && (cs == "Complete" || cs == "Stopped"):
		if t.idleSince.IsZero() {
			t.idleSince = now
		}
		if !t.idleSent && now.Sub(t.idleSince) >= p.Minutes("supercharger_idle_minutes") {
			t.idleSent = true
			data := pick(f, "battery_level", "geofence")
			data["minutes"] = int(now.Sub(t.idleSince).Minutes())
			emit(TypeSuperchargerIdle, data, "")
		}
	}

	parked := isParked(f)
	unattended := parked && f["is_user_present"] != true

	// Left unlocked.
	if unattended && f["locked"] == false {
		if t.unlockedSince.IsZero() {
			t.unlockedSince = now
		}
		if !t.unlockedSent && now.Sub(t.unlockedSince) >= p.Minutes("unlocked_minutes") {
			t.unlockedSent = true
			emit(TypeCarUnlocked, map[string]any{"minutes": int(now.Sub(t.unlockedSince).Minutes())}, "")
		}
	} else {
		t.unlockedSince, t.unlockedSent = time.Time{}, false
	}

	// Window open.
	if unattended && f["windows_open"] == true {
		if t.windowSince.IsZero() {
			t.windowSince = now
		}
		if !t.windowSent && now.Sub(t.windowSince) >= p.Minutes("window_open_minutes") {
			t.windowSent = true
			emit(TypeWindowOpen, map[string]any{"minutes": int(now.Sub(t.windowSince).Minutes())}, "")
		}
	} else {
		t.windowSince, t.windowSent = time.Time{}, false
	}

	// Door, trunk or frunk open.
	var parts []string
	for _, k := range []string{"doors_open", "trunk_open", "frunk_open"} {
		if f[k] == true {
			parts = append(parts, strings.TrimSuffix(k, "_open"))
		}
	}
	if unattended && len(parts) > 0 {
		if t.doorSince.IsZero() {
			t.doorSince = now
		}
		if !t.doorSent && now.Sub(t.doorSince) >= p.Minutes("door_open_minutes") {
			t.doorSent = true
			emit(TypeDoorOpen, map[string]any{"minutes": int(now.Sub(t.doorSince).Minutes()), "parts": parts}, "")
		}
	} else {
		t.doorSince, t.doorSent = time.Time{}, false
	}

	// Charge port open without a cable.
	if fire, m := timed(&t.portSince, &t.portSent, parked && f["charge_port_door_open"] == true && f["plugged_in"] == false, now, p.Minutes("charge_port_open_minutes")); fire {
		emit(TypeChargePortOpen, map[string]any{"minutes": m}, "")
	}
	// Climate left on with nobody in the car (Dog and Camp Mode included: the owner can switch
	// this type off).
	if fire, m := timed(&t.climateSince, &t.climateSent, unattended && f["is_climate_on"] == true, now, p.Minutes("climate_on_minutes")); fire {
		emit(TypeClimateLeftOn, map[string]any{"minutes": m}, "")
	}
	// Cabin hot while parked: once until it cools 3 °C below the threshold. Unlike transitions it
	// fires on the first snapshot too: a hot cabin matters even right after a restart.
	if c, ok := num(f["inside_temp_c"]); ok {
		limit := p.Get("cabin_hot_celsius")
		switch {
		case parked && c >= limit && !t.hotSent:
			t.hotSent = true
			emit(TypeCabinHot, map[string]any{"inside_temp_c": roundTo(c, 1)}, "")
		case c < limit-cabinHysteresis || !parked:
			t.hotSent = false
		}
	}
	// Sentry Mode and geofence transitions (noisy, off by default).
	if on, ok := f["sentry_mode"].(bool); ok {
		if t.sentry != nil && *t.sentry != on {
			emit(TypeSentryChanged, map[string]any{"on": on}, "")
		}
		t.sentry = &on
	}
	// The hub keeps a cleared geofence as nil: a missing key is "not known yet" (no event), a nil
	// or empty one is "outside every geofence".
	if v, present := f["geofence"]; present {
		g, _ := v.(string)
		if t.geofence != nil && *t.geofence != g {
			if *t.geofence != "" {
				emit(TypeGeofenceLeft, map[string]any{"geofence": *t.geofence}, "")
			}
			if g != "" {
				emit(TypeGeofenceEntered, map[string]any{"geofence": g}, "")
			}
		}
		t.geofence = &g
	}

	// TeslaMate itself reports the car unhealthy; 10 minutes rides out a single bad poll.
	if fire, _ := timed(&t.unhealthySince, &t.unhealthySent, f["healthy"] == false, now, unhealthyFor); fire {
		emit(TypeTeslaMateUnhealthy, map[string]any{"minutes": int(unhealthyFor.Minutes())}, "")
	}

	// Odometer milestones: each multiple of the owner's step, once (the key survives restarts).
	// A new step re-bases without reporting.
	if odo, ok := num(f["odometer_km"]); ok && odo > 0 {
		step := p.Get("odometer_every_km")
		idx := int(odo / step)
		if t.odoStep == step && t.odoIndex >= 0 && idx > t.odoIndex {
			km := int(float64(idx) * step)
			emit(TypeOdometerMilestone, map[string]any{"km": km}, fmt.Sprintf("odometer:%d:%d", carID, km))
		}
		t.odoStep, t.odoIndex = step, idx
	}

	// Drive summary: from the moment TeslaMate says driving until it stops (a drive already under
	// way at the first snapshot is not summarized: its start is unknown).
	driving := f["state"] == "driving"
	switch {
	case driving && t.drive == nil && seen:
		odo, _ := num(f["odometer_km"])
		lvl, _ := num(f["battery_level"])
		rng, _ := num(f["rated_range_km"])
		t.drive = &driveStart{at: now, odometer: odo, level: lvl, rangeKm: rng}
	case !driving && t.drive != nil && f["state"] != nil:
		start := t.drive
		t.drive = nil
		odo, okOdo := num(f["odometer_km"])
		if okOdo && start.odometer > 0 && odo-start.odometer >= minDriveKm {
			km, elapsed := odo-start.odometer, now.Sub(start.at)
			data := map[string]any{"distance_km": roundTo(km, 1), "minutes": int(elapsed.Minutes())}
			if lvl, ok := num(f["battery_level"]); ok && start.level > 0 {
				data["battery_used_percent"] = int(start.level - lvl)
			}
			// Average speed over the whole drive, stops included, like the live drive notification.
			if elapsed >= time.Minute {
				data["avg_speed_kmh"] = int(km/elapsed.Hours() + 0.5)
			}
			// The rated range used; the engine turns it into kWh with the car's efficiency, the
			// way TeslaMate estimates a drive's energy.
			if rng, ok := num(f["rated_range_km"]); ok && start.rangeKm > 0 && start.rangeKm >= rng {
				data[ratedRangeUsedKey] = start.rangeKm - rng
			}
			emit(TypeDriveSummary, data, "")
		}
	}

	// Tire pressure: the car's soft warning per wheel, plus the owner's own threshold.
	var low []string
	minBar := p.Get("tire_pressure_min_bar")
	warn, _ := f["tpms_soft_warning"].(map[string]any)
	bars, _ := f["tpms_bar"].(map[string]any)
	for _, w := range wheels {
		on := warn[w] == true
		if on && !t.tpmsWarn[w] && seen {
			low = append(low, w)
		}
		t.tpmsWarn[w] = on

		bar, ok := bars[w].(float64)
		if !ok || minBar <= 0 || bar <= 0 {
			continue
		}
		if !t.tpmsBar[w] {
			t.tpmsBar[w] = true
			t.tpmsLow[w] = bar < minBar
			continue
		}
		switch {
		case bar < minBar && !t.tpmsLow[w]:
			t.tpmsLow[w] = true
			if !slices.Contains(low, w) {
				low = append(low, w)
			}
		case bar >= minBar+tireHysteresisBar:
			t.tpmsLow[w] = false
		}
	}
	if len(low) > 0 {
		data := map[string]any{"wheels": low}
		pressures := map[string]any{}
		for _, w := range low {
			if b, ok := bars[w].(float64); ok {
				pressures[w] = b
			}
		}
		if len(pressures) > 0 {
			data["pressure_bar"] = pressures
		}
		emit(TypeTirePressureLow, data, "")
	}

	// Car software update: once per version, remembered across restarts by the key.
	if f["update_available"] == true {
		v, _ := f["update_version"].(string)
		key := fmt.Sprintf("car_update:%d:%s", carID, v)
		data := map[string]any{}
		if v != "" {
			data["version"] = v
		}
		emit(TypeCarUpdateAvailable, data, key)
	}

	// Battery low while parked and unplugged: once per discharge. Plugging in, or
	// climbing back above the threshold with some margin, starts a new one. Like transitions, a
	// battery that is already low in the first snapshot (server restart) is not reported.
	if lvl, ok := f["battery_level"].(int); ok {
		pct := int(p.Get("battery_low_percent"))
		km := p.Get("battery_low_range_km")
		rng, haveRange := num(f["rated_range_km"])
		low := lvl < pct || (km > 0 && haveRange && rng < km)
		recovered := lvl >= pct+lowHysteresisPercent && (km <= 0 || !haveRange || rng >= km+lowHysteresisKm)
		switch {
		case f["plugged_in"] == true || recovered:
			t.lowSent = false
		case low && parked && !t.lowSent:
			t.lowSent = true
			if seen {
				data := map[string]any{"battery_level": lvl}
				if haveRange {
					data["rated_range_km"] = rng
				}
				emit(TypeBatteryLow, data, "")
			}
		}
	}

	// Software installed: the version changed. The hub restores the last version after
	// a restart, so an update installed while the server was down is still reported; the key
	// keeps it to once per version.
	if v, _ := f["software_version"].(string); v != "" {
		if t.version != "" && v != t.version {
			emit(TypeCarUpdated, map[string]any{"from": t.version, "to": v}, fmt.Sprintf("car_updated:%d:%s", carID, v))
		}
		t.version = v
	}

	// Unusual drain while parked: drain_percent points lost within one day of parking.
	level, haveLevel := f["battery_level"].(int)
	switch {
	case !parked:
		t.drainKnown, t.drainSent = false, false
	case !haveLevel:
	case !t.drainKnown || level > t.drainLevel:
		// New parking session, or a higher reading (noise, a top-up): restart the window.
		t.drainKnown, t.drainLevel, t.drainSince = true, level, now
	case now.Sub(t.drainSince) > drainWindow:
		// A new day of parking starts from the current level.
		t.drainLevel, t.drainSince, t.drainSent = level, now, false
	case !t.drainSent && t.drainLevel-level >= int(p.Get("drain_percent")):
		t.drainSent = true
		emit(TypeUnusualDrain, map[string]any{
			"drop_percent": t.drainLevel - level, "hours": roundTo(now.Sub(t.drainSince).Hours(), 1),
			"battery_level": level, "sentry_mode": f["sentry_mode"] == true,
		}, "")
	}
	return out
}

// Forget drops a car's state (it was removed from TeslaMate).
func (d *Detector) Forget(carID int32) {
	d.mu.Lock()
	delete(d.cars, carID)
	d.mu.Unlock()
}

// isParked: not driving and not charging. TeslaMate publishes shift_state only while the car
// is awake, so an unknown shift state counts as parked unless the car state says otherwise.
func isParked(f map[string]any) bool {
	if s, _ := f["shift_state"].(string); s == "D" || s == "R" || s == "N" {
		return false
	}
	if c, _ := f["charging_state"].(string); c == "Charging" || c == "Starting" {
		return false
	}
	st, _ := f["state"].(string)
	return st != "driving" && st != "charging" && st != "updating"
}

func pick(f map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := f[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

func roundTo(v float64, digits int) float64 {
	p := 1.0
	for range digits {
		p *= 10
	}
	return float64(int64(v*p+0.5)) / p
}

// ParkedDrop is the battery lost since the start of the car's current parking window (at most
// drainWindow, and no further back than this server's start), for daily_summary. ok is false
// when the detector has no window for the car or the window is shorter than an hour.
func (d *Detector) ParkedDrop(carID int32, level int, now time.Time) (drop int, hours float64, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.cars[carID]
	if t == nil || !t.drainKnown || now.Sub(t.drainSince) < time.Hour {
		return 0, 0, false
	}
	return max(0, t.drainLevel-level), now.Sub(t.drainSince).Hours(), true
}
