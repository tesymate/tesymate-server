package notify

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Live sessions: while a car charges or drives, paired Android phones that support it
// keep one ongoing notification up to date. Updates are ordinary end-to-end encrypted relay
// events of type live_session: the phone decrypts each one and replaces the notification.
//
// They go only to devices that registered the CapLiveSession capability: older apps would post
// every update as a new notification. iPhones whose owner turned it on get the same session as a
// Live Activity instead, which iOS can only draw from an unencrypted push (liveactivity.go).
// Direct channels never get them: a Telegram message a minute is not a notification.

// CapLiveSession is the device capability for ongoing session notifications.
const CapLiveSession = "live_session"

// Session kinds in the payload.
const (
	LiveCharge = "charge"
	LiveDrive  = "drive"
)

// How often a running session is refreshed, and how long an undelivered update stays useful.
const (
	liveChargeEvery = 2 * time.Minute
	liveDriveEvery  = 30 * time.Second
	liveTTL         = 5 * time.Minute
	liveEndTTL      = time.Hour // the "ended" message must still clear the notification later
)

type liveState struct {
	kind     string
	since    time.Time
	lastSent time.Time
	odometer float64 // at the start of a drive
	// started: this session's first update is still to be sent (a Live Activity start).
	started bool
	// last is the newest update's data, for the Live Activity's final state.
	last map[string]any
}

// liveKind is what the car is doing now: charge, drive or "".
func liveKind(f map[string]any) string {
	if cs, _ := f["charging_state"].(string); cs == "Charging" || cs == "Starting" {
		return LiveCharge
	}
	if f["state"] == "driving" {
		return LiveDrive
	}
	return ""
}

// observeLiveSession sends a start or refresh while a session runs and an end message after it.
func (e *Engine) observeLiveSession(ctx context.Context, carID int32, f map[string]any, now time.Time, st Settings) {
	if e.Relay == nil {
		return
	}
	e.mu.Lock()
	if e.live == nil {
		e.live = map[int32]*liveState{}
	}
	s := e.live[carID]
	kind := liveKind(f)
	var send bool
	var ended *liveState
	switch {
	case kind == "" && s != nil:
		ended = s
		delete(e.live, carID)
	case kind == "":
	case s == nil || s.kind != kind:
		odo, _ := num(f["odometer_km"])
		s = &liveState{kind: kind, since: now, odometer: odo, started: true}
		e.live[carID] = s
		send = true
	default:
		every := liveChargeEvery
		if kind == LiveDrive {
			every = liveDriveEvery
		}
		send = now.Sub(s.lastSent) >= every
	}
	var first bool
	var data map[string]any
	if send {
		s.lastSent = now
		first, s.started = s.started, false
		data = liveData(*s, f, now)
		s.last = data
	}
	e.mu.Unlock()

	if !st.Enabled(TypeLiveSession) {
		return
	}
	switch {
	case ended != nil:
		e.sendLive(ctx, carID, now, map[string]any{"kind": ended.kind, "ended": true}, Message{}, liveEndTTL)
		last := ended.last
		if last == nil {
			last = map[string]any{"kind": ended.kind, "started_at": ended.since.Unix()}
		}
		e.sendLiveActivity(ctx, carID, LiveActivityEnd, last, st, now)
	case send:
		e.sendLive(ctx, carID, now, data, RenderLive(data, e.carName(ctx, carID), st.Language, st.Location(), now), liveTTL)
		event := LiveActivityUpdate
		if first {
			event = LiveActivityStart
		}
		e.sendLiveActivity(ctx, carID, event, data, st, now)
	}
}

// liveData picks the values the notification shows (all of it stays end-to-end encrypted).
func liveData(s liveState, f map[string]any, now time.Time) map[string]any {
	data := map[string]any{"kind": s.kind, "started_at": s.since.Unix()}
	if s.kind == LiveCharge {
		for k, v := range pick(f, "battery_level", "charge_limit_soc", "time_to_full_charge_h", "charge_energy_added_kwh") {
			data[k] = v
		}
		if kw, ok := chargePowerKW(f); ok {
			data["charger_power_kw"] = kw
		}
		return data
	}
	for k, v := range pick(f, "battery_level", "rated_range_km", "speed_kmh") {
		data[k] = v
	}
	if odo, ok := num(f["odometer_km"]); ok && s.odometer > 0 && odo >= s.odometer {
		data["distance_km"] = roundTo(odo-s.odometer, 1)
	}
	elapsed := now.Sub(s.since)
	data["minutes"] = int(elapsed.Minutes())
	// Average speed over the whole drive, stops included, like the car's own trip meter.
	if km, ok := data["distance_km"].(float64); ok && km >= 0.5 && elapsed >= time.Minute {
		data["avg_speed_kmh"] = int(km/elapsed.Hours() + 0.5)
	}
	if r, ok := f["active_route"].(map[string]any); ok {
		if d, _ := r["destination"].(string); d != "" {
			data["destination"] = d
		}
		if m, ok := num(deref(r["minutes_to_arrival"])); ok {
			data["minutes_to_arrival"] = int(m + 0.5)
		}
		if km, ok := num(deref(r["distance_to_arrival_km"])); ok {
			data["distance_to_arrival_km"] = roundTo(km, 1)
		}
		if e, ok := num(deref(r["energy_at_arrival_percent"])); ok {
			data["energy_at_arrival_percent"] = int(e + 0.5)
		}
		if m, ok := num(deref(r["traffic_delay_min"])); ok {
			data["traffic_delay_min"] = int(m + 0.5)
		}
	}
	return data
}

// chargePowerKW is the charging power with one decimal. TeslaMate reports
// charger_power in whole kW, so 9.1 kW shows as 9. Voltage × current × phases gives the
// decimal, but only when it agrees with the reported power within 1 kW: on DC and with some
// three-phase chargers the car's voltage, current or phase count do not describe the real
// power, and then the whole number is the honest value.
func chargePowerKW(f map[string]any) (float64, bool) {
	reported, ok := num(f["charger_power_kw"])
	if !ok {
		return 0, false
	}
	v, okV := num(f["charger_voltage_v"])
	a, okA := num(f["charger_current_a"])
	if okV && okA && v > 0 && a > 0 {
		phases, _ := num(f["charger_phases"])
		phases = max(phases, 1)
		if kw := v * a * phases / 1000; math.Abs(kw-reported) < 1 {
			return roundTo(kw, 1), true
		}
	}
	return reported, true
}

func deref(v any) any {
	if p, ok := v.(*float64); ok {
		if p == nil {
			return nil
		}
		return *p
	}
	return v
}

// sendLive encrypts one update for the capable Android phones. The collapse key is per car, so
// an offline phone gets only the newest update.
func (e *Engine) sendLive(ctx context.Context, carID int32, now time.Time, data map[string]any, msg Message, ttl time.Duration) {
	var targets []Device
	for _, d := range e.devices(ctx) {
		if d.Platform == "android" && slices.Contains(d.Capabilities, CapLiveSession) {
			targets = append(targets, d)
		}
	}
	if len(targets) == 0 {
		return
	}
	ev := Event{Type: TypeLiveSession, CarID: carID, Time: now, Data: data}
	_, _ = e.sendDevicesWith(ctx, targets, ev, msg, SendOptions{CollapseKey: fmt.Sprintf("live-%d", carID), TTL: ttl})
}

// RenderLive writes the ongoing notification for a session update.
func RenderLive(d map[string]any, carName, lang string, loc *time.Location, now time.Time) Message {
	tr := lang == "tr"
	pct := func(v any) string {
		n, _ := num(v)
		if tr {
			return fmt.Sprintf("%%%d", int(n))
		}
		return fmt.Sprintf("%d%%", int(n))
	}
	var title string
	var lines []string
	switch d["kind"] {
	case LiveCharge:
		// One value per line, each behind the same icon in every language (like the
		// daily summary). Android shows the title and the first line collapsed.
		title = map[bool]string{false: "Charging", true: "Şarj ediliyor"}[tr]
		if _, ok := num(d["battery_level"]); ok {
			title += " · " + pct(d["battery_level"])
		}
		if kw, ok := num(d["charger_power_kw"]); ok && kw > 0 {
			lines = append(lines, "⚡ "+numText(roundTo(kw, 1), tr)+" kW")
		}
		if _, ok := num(d["charge_limit_soc"]); ok {
			lines = append(lines, "🎯 "+map[bool]string{false: "Target ", true: "Hedef "}[tr]+pct(d["charge_limit_soc"]))
		}
		if h, ok := num(d["time_to_full_charge_h"]); ok && h > 0 {
			done := now.Add(time.Duration(h * float64(time.Hour))).In(loc).Format("15:04")
			lines = append(lines, "🕒 "+map[bool]string{false: "Done ~", true: "Bitiş ~"}[tr]+done)
		}
		if kwh, ok := num(d["charge_energy_added_kwh"]); ok && kwh > 0 {
			lines = append(lines, "🔋 +"+numText(roundTo(kwh, 1), tr)+" kWh")
		}
	case LiveDrive:
		return renderDrive(d, carName, tr, pct, loc, now)
	}
	if carName != "" {
		title = carName + ": " + title
	}
	return Message{Title: title, Body: strings.Join(lines, "\n")}
}

// renderDrive: the title carries the trip so far (distance, average speed, time), the first
// line the navigation (destination, arrival, distance left, battery at arrival, traffic) and the
// second the battery. Android shows the title and first line collapsed, everything expanded.
func renderDrive(d map[string]any, carName string, tr bool, pct func(any) string, loc *time.Location, now time.Time) Message {
	w := func(en, trText string) string {
		if tr {
			return trText
		}
		return en
	}
	title := w("Driving", "Sürüşte")
	if km, ok := num(d["distance_km"]); ok {
		title += " · " + numText(km, tr) + " km"
	}
	if v, ok := num(d["avg_speed_kmh"]); ok {
		title += " · " + w("avg ", "ort. ") + fmt.Sprintf("%d %s", int(v), w("km/h", "km/s"))
	}
	if m, ok := num(d["minutes"]); ok && m >= 1 {
		title += " · " + durationText(int(m), tr)
	}
	if carName != "" {
		title = carName + ": " + title
	}

	var lines []string
	if dest, _ := d["destination"].(string); dest != "" {
		nav := []string{"→ " + dest}
		if m, ok := num(d["minutes_to_arrival"]); ok {
			nav[0] += " " + now.Add(time.Duration(m)*time.Minute).In(loc).Format("15:04")
		}
		if km, ok := num(d["distance_to_arrival_km"]); ok {
			if km < 10 {
				nav = append(nav, numText(roundTo(km, 1), tr)+" km")
			} else {
				nav = append(nav, fmt.Sprintf("%.0f km", km))
			}
		}
		if _, ok := num(d["energy_at_arrival_percent"]); ok {
			nav = append(nav, w("at arrival ", "varışta ")+pct(d["energy_at_arrival_percent"]))
		}
		if m, ok := num(d["traffic_delay_min"]); ok && m >= 1 {
			nav = append(nav, fmt.Sprintf("+%d %s", int(m), w("min traffic", "dk trafik")))
		}
		lines = append(lines, strings.Join(nav, " · "))
	}
	var battery []string
	if _, ok := num(d["battery_level"]); ok {
		battery = append(battery, pct(d["battery_level"]))
	}
	if r, ok := num(d["rated_range_km"]); ok {
		battery = append(battery, fmt.Sprintf("%.0f km %s", r, w("range", "menzil")))
	}
	if len(battery) > 0 {
		lines = append(lines, strings.Join(battery, " · "))
	}
	return Message{Title: title, Body: strings.Join(lines, "\n")}
}

// numText writes a number with at most one decimal, with a decimal comma in Turkish.
func numText(v float64, tr bool) string {
	s := trimFloat(v)
	if tr {
		return strings.Replace(s, ".", ",", 1)
	}
	return s
}

// durationText writes minutes as "34 min" / "1 h 12 min" ("34 dk" / "1 sa 12 dk").
func durationText(m int, tr bool) string {
	h, unitH, unitM := m/60, "h", "min"
	if tr {
		unitH, unitM = "sa", "dk"
	}
	if h == 0 {
		return fmt.Sprintf("%d %s", m, unitM)
	}
	if m%60 == 0 {
		return fmt.Sprintf("%d %s", h, unitH)
	}
	return fmt.Sprintf("%d %s %d %s", h, unitH, m%60, unitM)
}
