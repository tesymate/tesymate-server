package notify

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// CarStatus is what daily_summary needs from the database: the MQTT snapshot has
// neither the parking place's address nor when the temperatures were measured.
type CarStatus struct {
	// Place is where the last drive ended: the geofence name, else the street and city.
	Place string
	// ParkedSince is the end of the last drive.
	ParkedSince *time.Time
	// TempsAt is when the car last reported temperatures; TeslaMate stores them only while
	// the car is awake, so in the morning they are often hours old.
	TempsAt           *time.Time
	InsideC, OutsideC *float64
}

// tempsFresh is how old temperatures may be before the summary says when they were measured.
const tempsFresh = 2 * time.Hour

// dailySummary sends the car's state once per car, day and daily_summary_time, from that time in
// the owner's time zone, within reminderWindow (a car whose data arrives late still gets it that
// morning). The time is part of the key: moving it later on a day whose summary already
// went out sends one at the new time, instead of nothing until the next day.
func (e *Engine) dailySummary(ctx context.Context, carID int32, f map[string]any, now time.Time, st Settings) {
	if !st.Enabled(TypeDailySummary) {
		return
	}
	loc := st.Location()
	local := now.In(loc)
	minute := int(st.Params.Get("daily_summary_time"))
	at := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc).Add(time.Duration(minute) * time.Minute)
	if local.Before(at) || !local.Before(at.Add(reminderWindow)) {
		return
	}
	level, ok := f["battery_level"].(int)
	if !ok {
		return // nothing from MQTT yet; try again on the next tick
	}
	key := fmt.Sprintf("daily_summary:%d:%s@%d", carID, local.Format(time.DateOnly), minute)
	e.mu.Lock()
	done := e.sentKeys[key]
	e.mu.Unlock()
	if done {
		return
	}
	var cs CarStatus
	if e.CarStatus != nil {
		var err error
		if cs, err = e.CarStatus(ctx, carID); err != nil {
			e.Log.Warn("notifications: daily summary", "err", err)
		}
	}
	data := dailyData(f, cs, level, now, loc, st.Params)
	if e.detector != nil && isParked(f) {
		if drop, hours, ok := e.detector.ParkedDrop(carID, level, now); ok && drop > 0 {
			data["drain_percent"], data["drain_hours"] = drop, roundTo(hours, 0)
		}
	}
	e.Dispatch(ctx, Event{Type: TypeDailySummary, CarID: carID, Time: now, Data: data, Key: key})
}

// dailyData collects the summary's values. Clock times are written in the owner's time zone
// here, since Render does not know it; everything stays JSON-friendly for webhooks and pushes.
func dailyData(f map[string]any, cs CarStatus, level int, now time.Time, loc *time.Location, p Params) map[string]any {
	clock := func(t time.Time) string { return t.In(loc).Format("15:04") }
	d := map[string]any{"battery_level": level}
	for _, k := range []string{"rated_range_km", "est_range_km"} {
		if v, ok := num(f[k]); ok {
			d["range_km"] = roundTo(v, 0)
			break
		}
	}
	if v, ok := f["charge_limit_soc"].(int); ok {
		d["charge_limit_soc"] = v
	}
	if v, ok := f["locked"].(bool); ok {
		d["locked"] = v
	}

	// Charging: what the owner wants to know at a glance.
	cstate, _ := f["charging_state"].(string)
	switch {
	case cstate == "Charging" || cstate == "Starting":
		d["charge"] = "charging"
		if h, ok := num(f["time_to_full_charge_h"]); ok && h > 0 {
			d["charge_done_at"] = clock(now.Add(time.Duration(h * float64(time.Hour))))
		}
	case f["plugged_in"] == true:
		d["charge"] = "plugged"
		if cstate == "Complete" {
			d["charge"] = "complete"
		} else if s, ok := f["scheduled_charging_start_time"].(time.Time); ok && s.After(now) && s.Sub(now) < 24*time.Hour {
			d["charge"] = "scheduled"
			d["scheduled_at"] = clock(s)
		}
	case f["plugged_in"] == false:
		d["charge"] = "unplugged"
	}

	// Place: the live geofence, else where the last drive ended (not while driving).
	place, _ := f["geofence"].(string)
	if place == "" && isParked(f) {
		place = cs.Place
	}
	if place != "" {
		d["place"] = place
	}
	if isParked(f) && cs.ParkedSince != nil && now.Sub(*cs.ParkedSince) >= time.Hour {
		d["parked_hours"] = int(now.Sub(*cs.ParkedSince).Hours())
	}

	// Temperatures: the database's reading has a time; the snapshot's does not.
	inside, outside := cs.InsideC, cs.OutsideC
	if inside == nil && outside == nil {
		if v, ok := num(f["inside_temp_c"]); ok {
			inside = &v
		}
		if v, ok := num(f["outside_temp_c"]); ok {
			outside = &v
		}
	} else if cs.TempsAt != nil && now.Sub(*cs.TempsAt) > tempsFresh {
		// temps_at stays for webhook consumers; the text shows the age, since a clock time
		// alone hides that the reading may be days old.
		d["temps_at"] = clock(*cs.TempsAt)
		d["temps_hours"] = int(now.Sub(*cs.TempsAt).Hours())
	}
	if outside != nil {
		d["outside_temp_c"] = roundTo(*outside, 0)
	}
	if inside != nil {
		d["inside_temp_c"] = roundTo(*inside, 0)
	}

	// Alerts: only what needs attention.
	var open []string
	for _, x := range []struct{ field, name string }{
		{"doors_open", "doors"}, {"windows_open", "windows"}, {"trunk_open", "trunk"}, {"frunk_open", "frunk"},
	} {
		if f[x.field] == true {
			open = append(open, x.name)
		}
	}
	if f["charge_port_door_open"] == true && f["plugged_in"] == false {
		open = append(open, "chargePort")
	}
	if len(open) > 0 {
		d["open"] = open
	} else if f["doors_open"] == false && f["windows_open"] == false {
		d["closed"] = true // Say so when everything is shut, not only when something is open
	}
	bars, _ := f["tpms_bar"].(map[string]any)
	warn, _ := f["tpms_soft_warning"].(map[string]any)
	minBar := p.Get("tire_pressure_min_bar")
	var low []string
	pressure := map[string]any{}
	for _, w := range wheels {
		b, haveBar := num(bars[w])
		if warn[w] == true || (haveBar && minBar > 0 && b < minBar) {
			low = append(low, w)
			if haveBar {
				pressure[w] = roundTo(b, 1)
			}
		}
	}
	if len(low) > 0 {
		d["tires_low"], d["pressure_bar"] = low, pressure
	}
	if f["update_available"] == true {
		if v, _ := f["update_version"].(string); v != "" {
			d["update_version"] = shortVersion(v)
		}
	}
	// Sentry Mode and climate both ways, when the car reported them.
	if v, ok := f["sentry_mode"].(bool); ok {
		d["sentry_mode"] = v
	}
	if v, ok := f["is_climate_on"].(bool); ok {
		d["climate_on"] = v
	}
	return d
}

// Icons in front of the summary's items. They are the same in every language, so the
// owner finds an item by its icon at a glance; alert lines keep the ⚠ of their texts.
const (
	icPlace    = "📍"
	icLocked   = "🔒"
	icUnlocked = "🔓"
	icBattery  = "🔋"
	icLow      = "🪫"
	icPlug     = "🔌"
	icCharging = "⚡"
	icTemp     = "🌡️"
	icParked   = "🅿️"
	icClosed   = "🚪"
	icSentry   = "🛡️"
	icClimate  = "❄️"
	icDrain    = "📉"
	icUpdate   = "⬆️"
)

// lowBattery is the level from which the summary shows the empty battery icon.
const lowBattery = 20

// renderDaily writes the summary as short lines: place and lock, battery and charging,
// temperatures and parking, doors, Sentry Mode and climate, then one line per thing that needs
// attention. Every item starts with its icon.
func renderDaily(d map[string]any, x map[string]string, u Units) string {
	const sep = " · "
	var lines []string
	add := func(parts ...string) {
		var keep []string
		for _, p := range parts {
			if p != "" {
				keep = append(keep, p)
			}
		}
		if len(keep) > 0 {
			lines = append(lines, strings.Join(keep, sep))
		}
	}

	icon := func(ic, s string) string {
		if s == "" {
			return ""
		}
		return ic + " " + s
	}

	place, _ := d["place"].(string)
	lock := ""
	switch d["locked"] {
	case true:
		lock = icon(icLocked, x["dLocked"])
	case false:
		lock = icon(icUnlocked, x["dUnlocked"])
	}
	add(icon(icPlace, place), lock)

	rng := ""
	if r, ok := num(d["range_km"]); ok {
		rng = fmt.Sprintf(x["dRange"], wholeDistanceText(r, u, ""))
	}
	charge := ""
	switch c, _ := d["charge"].(string); c {
	case "charging":
		charge = x["dCharging"]
		if t, _ := d["charge_done_at"].(string); t != "" {
			charge = fmt.Sprintf(x["dChargingUntil"], t, percentText(d["charge_limit_soc"], x))
		}
	case "scheduled":
		t, _ := d["scheduled_at"].(string)
		charge = fmt.Sprintf(x["dScheduled"], t)
	case "complete":
		charge = x["dComplete"]
	case "plugged":
		charge = x["dPlugged"]
	case "unplugged":
		charge = x["dUnplugged"]
	}
	if l, ok := num(d["charge_limit_soc"]); ok && charge != "" && d["charge"] != "charging" {
		charge += fmt.Sprintf(x["dLimit"], int(l))
	}
	if d["charge"] == "charging" {
		charge = icon(icCharging, charge)
	} else {
		charge = icon(icPlug, charge)
	}
	battery := icBattery
	if l, ok := num(d["battery_level"]); ok && l <= lowBattery {
		battery = icLow
	}
	add(icon(battery, percentText(d["battery_level"], x)), rng, charge)

	temps := ""
	out, haveOut := num(d["outside_temp_c"])
	in, haveIn := num(d["inside_temp_c"])
	switch {
	case haveOut && haveIn:
		temps = fmt.Sprintf(x["dTemps"], temperatureText(out, u), temperatureText(in, u))
	case haveOut:
		temps = fmt.Sprintf(x["dOutside"], temperatureText(out, u))
	case haveIn:
		temps = fmt.Sprintf(x["dInside"], temperatureText(in, u))
	}
	if h, ok := num(d["temps_hours"]); ok && temps != "" {
		temps += ago(x, "dTempsHoursAgo", "dTempsDaysAgo", int(h))
	} else if t, _ := d["temps_at"].(string); t != "" && temps != "" {
		temps += fmt.Sprintf(x["dTempsAt"], t)
	}
	parked := ""
	if h, ok := num(d["parked_hours"]); ok {
		parked = ago(x, "dParkedHours", "dParkedDays", int(h))
	}
	add(icon(icTemp, temps), icon(icParked, parked))

	closed, sentry, climate := "", "", ""
	if d["closed"] == true {
		closed = icon(icClosed, x["dClosed"])
	}
	switch d["sentry_mode"] {
	case true:
		sentry = icon(icSentry, x["dSentry"])
	case false:
		sentry = icon(icSentry, x["dSentryOff"])
	}
	switch d["climate_on"] {
	case true:
		climate = icon(icClimate, x["dClimateOn"])
	case false:
		climate = icon(icClimate, x["dClimateOff"])
	}
	add(closed, sentry, climate)

	if drop, ok := num(d["drain_percent"]); ok {
		h, _ := num(d["drain_hours"])
		add(icon(icDrain, fmt.Sprintf(x["dDrain"], int(drop), int(h))))
	}
	if parts := strs(d["open"]); len(parts) > 0 {
		names := make([]string, 0, len(parts))
		for _, p := range parts {
			names = append(names, orKey(x, p))
		}
		add(fmt.Sprintf(x["dOpen"], strings.Join(names, ", ")))
	}
	if ws := strs(d["tires_low"]); len(ws) > 0 {
		names := make([]string, 0, len(ws))
		for _, w := range ws {
			n := orKey(x, w)
			if b, ok := num(mapAny(d["pressure_bar"])[w]); ok {
				n += " " + pressureText(b, u)
			}
			names = append(names, n)
		}
		add(fmt.Sprintf(x["dTires"], strings.Join(names, ", ")))
	}
	if v, _ := d["update_version"].(string); v != "" {
		add(icon(icUpdate, fmt.Sprintf(x["dUpdate"], v)))
	}
	return strings.Join(lines, "\n")
}

// ago writes a duration in hours, or in whole days from two days on.
func ago(x map[string]string, hoursKey, daysKey string, h int) string {
	if h >= 48 {
		return fmt.Sprintf(x[daysKey], h/24)
	}
	return fmt.Sprintf(x[hoursKey], h)
}

func orKey(x map[string]string, k string) string {
	if v := x[k]; v != "" {
		return v
	}
	return k
}
