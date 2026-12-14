package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Settings are the owner's notification settings.
type Settings struct {
	// Language of the messages ("en", "tr"); the app saves its own language here.
	Language string
	// Disabled lists the types the owner switched off. Storing the off list (not the on list)
	// means types added by a newer server start enabled.
	Disabled []string
	// Switched lists the types that start off (EventType.Off) and the owner switched on.
	Switched []string
	Params   Params
	// Timezone is the owner's IANA time zone, saved by the app; "" means the server's own.
	Timezone string
	// Cars holds the cars with settings of their own. A car not listed follows the
	// general settings above; a car listed uses its own on/off choices for every per-car type
	// and its own thresholds, falling back to the general value for a key it does not have.
	Cars map[int32]CarSettings
}

// CarSettings are one car's own notification settings. Only per-car types (PerCar)
// and their thresholds are kept; server-wide types always follow the general settings.
type CarSettings struct {
	Disabled []string `json:"disabled"`
	Switched []string `json:"switched"`
	Params   Params   `json:"params"`
}

// CustomCar reports whether a car has settings of its own.
func (s Settings) CustomCar(carID int32) bool {
	_, ok := s.Cars[carID]
	return ok
}

// ForCar returns the settings that apply to one car: the general settings for a car without
// its own (and for carID 0, server-wide events), otherwise the car's on/off choices for per-car
// types and its thresholds over the general ones.
func (s Settings) ForCar(carID int32) Settings {
	c, ok := s.Cars[carID]
	if carID == 0 || !ok {
		return s
	}
	out := s
	keep := func(general, own []string) []string {
		l := slices.DeleteFunc(slices.Clone(general), PerCar)
		for _, t := range own {
			if PerCar(t) {
				l = append(l, t)
			}
		}
		return l
	}
	out.Disabled, out.Switched = keep(s.Disabled, c.Disabled), keep(s.Switched, c.Switched)
	out.Params = Params{}
	for k, v := range s.Params {
		out.Params[k] = v
	}
	for k, v := range c.Params {
		if PerCarParam(k) {
			out.Params[k] = v
		}
	}
	return out
}

// StartCar gives a car settings of its own, copied from what applies to it now, so the first
// change for the car keeps every other choice as it was. A car that has its own is left as is.
func (s *Settings) StartCar(carID int32) {
	if s.CustomCar(carID) {
		return
	}
	c := CarSettings{Disabled: []string{}, Switched: []string{}, Params: Params{}}
	for _, t := range s.Disabled {
		if PerCar(t) {
			c.Disabled = append(c.Disabled, t)
		}
	}
	for _, t := range s.Switched {
		if PerCar(t) {
			c.Switched = append(c.Switched, t)
		}
	}
	for k, v := range s.Params {
		if PerCarParam(k) {
			c.Params[k] = v
		}
	}
	if s.Cars == nil {
		s.Cars = map[int32]CarSettings{}
	}
	s.Cars[carID] = c
}

// SetCarEnabled records a car's own choice for a per-car type (StartCar first). Other types are
// ignored.
func (s *Settings) SetCarEnabled(carID int32, t string, on bool) {
	if !PerCar(t) {
		return
	}
	s.StartCar(carID)
	view := Settings{Disabled: s.Cars[carID].Disabled, Switched: s.Cars[carID].Switched}
	view.SetEnabled(t, on)
	c := s.Cars[carID]
	c.Disabled, c.Switched = view.Disabled, view.Switched
	s.Cars[carID] = c
}

// MergeCarParams validates thresholds and applies the per-car ones to a car's own settings
// (StartCar first); server-wide keys are ignored, like keys this server does not know.
func (s *Settings) MergeCarParams(carID int32, in map[string]float64) string {
	own := map[string]float64{}
	for k, v := range in {
		if PerCarParam(k) {
			own[k] = v
		}
	}
	s.StartCar(carID)
	c := s.Cars[carID]
	p, msg := c.Params.Merge(own)
	if msg != "" {
		return msg
	}
	c.Params = p
	s.Cars[carID] = c
	return ""
}

// Location returns the owner's time zone, falling back to the server's.
func (s Settings) Location() *time.Location {
	if s.Timezone != "" {
		if loc, err := time.LoadLocation(s.Timezone); err == nil {
			return loc
		}
	}
	return time.Local
}

// Enabled reports whether a type is on.
func (s Settings) Enabled(t string) bool {
	if t == TypeTest {
		return true
	}
	if !DefaultEnabled(t) {
		return slices.Contains(s.Switched, t)
	}
	return !slices.Contains(s.Disabled, t)
}

// SetEnabled records the owner's choice for a type in whichever list departs from its default.
func (s *Settings) SetEnabled(t string, on bool) {
	drop := func(l []string) []string { return slices.DeleteFunc(l, func(x string) bool { return x == t }) }
	s.Disabled, s.Switched = drop(s.Disabled), drop(s.Switched)
	switch def := DefaultEnabled(t); {
	case def && !on:
		s.Disabled = append(s.Disabled, t)
	case !def && on:
		s.Switched = append(s.Switched, t)
	}
}

// Device is a phone paired for relay notifications.
type Device struct {
	Handle     string // opaque, issued by the relay
	PublicKey  []byte // X25519, generated on the phone
	Platform   string // ios, android
	Name       string
	CreatedAt  time.Time
	LastStatus *string // last relay result
	LastSentAt *time.Time
	// Capabilities the app declared when pairing (CapLiveSession); empty for older apps.
	Capabilities []string
}

// Store persists settings, channels, devices and delivery state (tesymate schema).
type Store interface {
	Settings(ctx context.Context) (Settings, error)
	Channels(ctx context.Context) ([]Channel, error)
	ChannelResult(ctx context.Context, id int32, sendErr error) error
	Devices(ctx context.Context) ([]Device, error)
	DeviceResult(ctx context.Context, handle, status string) error
	DeleteDevice(ctx context.Context, handle string) error
	// MarkSent records a once-only key and reports whether it was new.
	MarkSent(ctx context.Context, key string) (bool, error)
	State(ctx context.Context, key string) (string, error)
	SetState(ctx context.Context, key, value string) error
}

// Releases is what the periodic release check needs (from versions.Checker).
type Releases struct {
	ServerUpdate      string // newer Tesymate server version, or ""
	TeslaMateUpdate   string // newer TeslaMate version, or ""
	TeslaMateRequired string // minimum TeslaMate version when the installed one is older, or ""
}

// DataHealth is the stale-data verdict for one car (internal/datastatus).
type DataHealth struct {
	Stale          bool
	Reason         string
	ThresholdHours int
}

// Engine watches the live state, runs the periodic checks and delivers events.
type Engine struct {
	Store  Store
	Sender *Sender
	Relay  *Relay // nil when relay notifications are off
	Log    *slog.Logger

	// Snapshots returns the live state of every car the MQTT subscriber knows.
	Snapshots func() map[int32]map[string]any
	// CarNames maps car IDs to their names (all cars in TeslaMate).
	CarNames func(ctx context.Context) (map[int32]CarLabel, error)
	// DataHealth evaluates the stale-data rule for a car; ok is false when it cannot.
	DataHealth func(ctx context.Context, carID int32) (DataHealth, bool)
	// Releases reports available updates; nil when the update check is off.
	Releases func(ctx context.Context) Releases
	// MQTTConnected reports the broker connection; nil when MQTT is turned off.
	MQTTConnected func() bool
	// PingDB checks the database; nil turns the check off.
	PingDB func(ctx context.Context) error
	// Keys lists API keys, for api_key_created; nil turns it off.
	Keys func(ctx context.Context) ([]KeyInfo, error)
	// Summary totals a car's drives and charges between two instants, for weekly_summary.
	Summary func(ctx context.Context, carID int32, from, to time.Time) (Summary, error)
	// CarStatus reads the parking place and dated temperatures, for daily_summary; nil leaves
	// them out (the summary still goes, from the live state alone).
	CarStatus func(ctx context.Context, carID int32) (CarStatus, error)
	// ChargeSession reads the TeslaMate charging process that ended at or around at, for the
	// details of charge-end messages; nil sends them from the live state alone.
	ChargeSession func(ctx context.Context, carID int32, at time.Time) (ChargeSession, bool, error)
	// CarEfficiency reads the car's rated efficiency in kWh per km (TeslaMate's cars.efficiency),
	// for the energy in drive_summary; nil, false or an error leaves the energy out.
	CarEfficiency func(ctx context.Context, carID int32) (float64, bool, error)
	// ChargeSessionWait is the pause between reads while TeslaMate closes the process; default 15 s.
	ChargeSessionWait time.Duration
	// Units reads TeslaMate's display units for message values (the only source; the
	// app shows them and cannot change them); nil, or an error, writes km, °C and bar.
	Units func(ctx context.Context) (Units, error)
	// Version is this server's version, for server_updated ("dev" builds are ignored).
	Version string

	LiveInterval     time.Duration // default 10 s
	PeriodicInterval time.Duration // default 10 min
	Now              func() time.Time

	detector *Detector
	mu       sync.Mutex
	recent   map[string]time.Time // type+car → last sent, for the flap cooldown
	sentKeys map[string]bool      // once-only keys already handled by this process
	live     map[int32]*liveState // running charge or drive sessions

	mqttDownSince time.Time
	mqttLost      *bool // mqtt_lost was sent and mqtt_recovered not yet; loaded from the store once

	// The last settings, channels and devices read, so db_unreachable can still be delivered
	// while the database (where they live) is down.
	cache struct {
		settings *Settings
		units    *Units
		channels []Channel
		devices  []Device
		at       time.Time // last refresh of channels and devices
	}
	dbDownSince time.Time
	dbLostSent  bool
	failures    map[int32]int  // consecutive failures per channel
	failingSent map[int32]bool // channel_failing sent for the current streak
}

// KeyInfo is what api_key_created needs about a key.
type KeyInfo struct {
	ID        string
	Name      string
	CreatedAt time.Time
}

// Summary is a car's totals for weekly_summary.
type Summary struct {
	Drives         int
	DistanceKm     float64
	DurationMin    int
	EnergyUsedKwh  *float64
	Charges        int
	EnergyAddedKwh float64
	// ChargingEfficiency is energy added over energy drawn (0–1), nil when TeslaMate has no
	// drawn energy for the week's sessions.
	ChargingEfficiency *float64
}

// Thresholds of the system checks that are not owner-set.
const (
	dbDownFor       = 5 * time.Minute
	channelFailures = 3
)

// cooldown suppresses the same type for the same car in quick succession (a charger that
// flaps between charging and stopped).
const cooldown = 3 * time.Minute

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Run blocks until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	live := e.LiveInterval
	if live <= 0 {
		live = 10 * time.Second
	}
	periodic := e.PeriodicInterval
	if periodic <= 0 {
		periodic = 10 * time.Minute
	}
	lt := time.NewTicker(live)
	defer lt.Stop()
	e.checkVersion(ctx)
	// The first periodic check waits a little: right after start the MQTT heartbeat is unknown.
	pt := time.NewTimer(2 * time.Minute)
	defer pt.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-lt.C:
			e.ObserveLive(ctx)
		case <-pt.C:
			e.CheckPeriodic(ctx)
			pt.Reset(periodic)
		}
	}
}

// ObserveLive feeds every car's snapshot to the detector and dispatches what it finds.
func (e *Engine) ObserveLive(ctx context.Context) {
	if e.Snapshots == nil && e.MQTTConnected == nil && e.PingDB == nil {
		return
	}
	if e.detector == nil {
		e.detector = NewDetector()
	}
	now := e.now()
	e.checkDB(ctx, now)
	st, err := e.settings(ctx)
	if err != nil {
		e.Log.Warn("notifications: reading settings", "err", err)
		return
	}
	e.checkMQTT(ctx, now, st.Params)
	if e.Snapshots == nil {
		return
	}
	for id, snap := range e.Snapshots() {
		cs := st.ForCar(id) // the car's own settings, or the general ones
		for _, ev := range e.detector.Observe(id, snap, now, cs.Params) {
			if e.ChargeSession != nil && isChargeEnd(ev.Type) && cs.Enabled(ev.Type) {
				go e.dispatchChargeEnd(ctx, ev, cs.Location())
				continue
			}
			if ev.Type == TypeDriveSummary {
				ev.Data = e.driveEnergy(ctx, ev.CarID, ev.Data)
			}
			e.Dispatch(ctx, ev)
		}
		if ev, ok := notPluggedIn(id, snap, now, cs); ok {
			e.Dispatch(ctx, ev)
		}
		e.dailySummary(ctx, id, snap, now, cs)
		e.weeklySummary(ctx, id, now, cs)
		e.observeLiveSession(ctx, id, snap, now, cs)
	}
}

// driveEnergy replaces a drive summary's rated range used with the energy it took
// (energy_used_kwh, rated range × the car's efficiency, like TeslaMate's drive list). Without
// the efficiency the energy is left out.
func (e *Engine) driveEnergy(ctx context.Context, carID int32, d map[string]any) map[string]any {
	used, ok := num(d[ratedRangeUsedKey])
	if !ok {
		return d
	}
	out := make(map[string]any, len(d))
	for k, v := range d {
		if k != ratedRangeUsedKey {
			out[k] = v
		}
	}
	if e.CarEfficiency == nil {
		return out
	}
	eff, ok, err := e.CarEfficiency(ctx, carID)
	if err != nil {
		e.Log.Warn("notifications: reading the car's efficiency", "err", err)
		return out
	}
	if ok && eff > 0 {
		out["energy_used_kwh"] = roundTo(used*eff, 1)
	}
	return out
}

// units returns the units messages are written in: TeslaMate's display units, falling
// back to the last ones read (or km, °C and bar) when its settings cannot be read.
func (e *Engine) units(ctx context.Context) Units {
	if e.Units == nil {
		return Units{}
	}
	u, err := e.Units(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		e.cache.units = &u
		return u
	}
	if e.cache.units != nil {
		return *e.cache.units
	}
	return Units{}
}

// settings reads the settings, falling back to the last ones read while the database is down.
func (e *Engine) settings(ctx context.Context) (Settings, error) {
	st, err := e.Store.Settings(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		e.cache.settings = &st
		return st, nil
	}
	if e.cache.settings != nil {
		return *e.cache.settings, nil
	}
	return st, err
}

func (e *Engine) channels(ctx context.Context) []Channel {
	cs, err := e.Store.Channels(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.Log.Warn("notifications: reading channels", "err", err)
		return e.cache.channels
	}
	e.cache.channels = cs
	return cs
}

func (e *Engine) devices(ctx context.Context) []Device {
	ds, err := e.Store.Devices(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.Log.Warn("notifications: reading devices", "err", err)
		return e.cache.devices
	}
	e.cache.devices = ds
	return ds
}

// checkDB reports a database that stays unreachable for dbDownFor, and once when it is back.
// Nothing about it can be stored, so the state lives in memory only.
func (e *Engine) checkDB(ctx context.Context, now time.Time) {
	if e.PingDB == nil {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := e.PingDB(pctx)
	cancel()
	if err == nil {
		e.dbDownSince = time.Time{}
		// Keep the delivery targets fresh while the database is up: they are what an outage
		// alert is sent to.
		if now.Sub(e.cache.at) >= time.Minute {
			e.cache.at = now
			e.channels(ctx)
			if e.Relay != nil {
				e.devices(ctx)
			}
		}
		if e.dbLostSent {
			e.dbLostSent = false
			e.Dispatch(ctx, Event{Type: TypeDBRecovered, Time: now})
		}
		return
	}
	if e.dbDownSince.IsZero() {
		e.dbDownSince = now
	}
	if !e.dbLostSent && now.Sub(e.dbDownSince) >= dbDownFor {
		e.dbLostSent = true
		e.Log.Warn("notifications: database unreachable", "err", err)
		e.Dispatch(ctx, Event{Type: TypeDBUnreachable, Time: now, Data: map[string]any{"minutes": int(now.Sub(e.dbDownSince).Minutes())}})
	}
}

// checkVersion reports, once, that the server starts with a version other than last time.
func (e *Engine) checkVersion(ctx context.Context) {
	if e.Version == "" || e.Version == "dev" {
		return
	}
	was, err := e.Store.State(ctx, "server_version")
	if err != nil || was == e.Version {
		return
	}
	e.setState(ctx, "server_version", e.Version)
	if was != "" {
		e.Dispatch(ctx, Event{Type: TypeServerUpdated, Time: e.now(), Data: map[string]any{"from": was, "to": e.Version}, Key: "server_updated:" + e.Version})
	}
}

// checkKeys reports API keys created since the last check (keys are made with the CLI, in
// another process). The first run only remembers the newest key.
func (e *Engine) checkKeys(ctx context.Context) {
	if e.Keys == nil {
		return
	}
	keys, err := e.Keys(ctx)
	if err != nil {
		return
	}
	was, err := e.Store.State(ctx, "api_keys_seen")
	if err != nil {
		return
	}
	since, _ := time.Parse(time.RFC3339Nano, was)
	newest := since
	for _, k := range keys {
		if k.CreatedAt.After(newest) {
			newest = k.CreatedAt
		}
		if was != "" && k.CreatedAt.After(since) {
			e.Dispatch(ctx, Event{Type: TypeAPIKeyCreated, Time: e.now(), Data: map[string]any{"name": k.Name}, Key: "api_key_created:" + k.ID})
		}
	}
	if was == "" || newest.After(since) {
		if newest.IsZero() {
			newest = e.now()
		}
		e.setState(ctx, "api_keys_seen", newest.UTC().Format(time.RFC3339Nano))
	}
}

// weeklySummary sends the last seven days on the owner's weekday and time (their time zone),
// within reminderWindow; once per car, ISO week and chosen day and time.
func (e *Engine) weeklySummary(ctx context.Context, carID int32, now time.Time, st Settings) {
	if e.Summary == nil || !st.Enabled(TypeWeeklySummary) {
		return
	}
	local := now.In(st.Location())
	day := int(local.Weekday()) // Sunday 0
	if day == 0 {
		day = 7
	}
	if day != int(st.Params.Get("weekly_summary_day")) {
		return
	}
	minute := int(st.Params.Get("weekly_summary_time"))
	at := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location()).Add(time.Duration(minute) * time.Minute)
	if local.Before(at) || !local.Before(at.Add(reminderWindow)) {
		return
	}
	// The day and time are part of the key, as for daily_summary: moving them within
	// the week sends the summary at the new moment.
	year, week := local.ISOWeek()
	key := fmt.Sprintf("weekly_summary:%d:%d-W%02d@%d-%d", carID, year, week, day, minute)
	e.mu.Lock()
	done := e.sentKeys[key]
	e.mu.Unlock()
	if done {
		return
	}
	sum, err := e.Summary(ctx, carID, now.Add(-7*24*time.Hour), now)
	if err != nil {
		e.Log.Warn("notifications: weekly summary", "err", err)
		return
	}
	data := map[string]any{
		"drives": sum.Drives, "distance_km": roundTo(sum.DistanceKm, 0), "duration_minutes": sum.DurationMin,
		"charges": sum.Charges, "energy_added_kwh": roundTo(sum.EnergyAddedKwh, 1),
	}
	if sum.EnergyUsedKwh != nil {
		data["energy_used_kwh"] = roundTo(*sum.EnergyUsedKwh, 1)
		if sum.DistanceKm > 0.1 {
			data["wh_per_km"] = roundTo(*sum.EnergyUsedKwh*1000/sum.DistanceKm, 0)
		}
	}
	if sum.ChargingEfficiency != nil {
		data["charging_efficiency_percent"] = roundTo(*sum.ChargingEfficiency*100, 0)
	}
	e.Dispatch(ctx, Event{Type: TypeWeeklySummary, CarID: carID, Time: now, Data: data, Key: key})
}

// CheckPeriodic runs the release and stale-data checks.
func (e *Engine) CheckPeriodic(ctx context.Context) {
	now := e.now()
	e.checkKeys(ctx)
	if e.Releases != nil {
		r := e.Releases(ctx)
		for _, x := range []struct{ typ, version string }{
			{TypeServerUpdate, r.ServerUpdate},
			{TypeTeslaMateUpdate, r.TeslaMateUpdate},
			{TypeTeslaMateRequired, r.TeslaMateRequired},
		} {
			if x.version != "" {
				e.Dispatch(ctx, Event{Type: x.typ, Time: now, Data: map[string]any{"version": x.version}, Key: x.typ + ":" + x.version})
			}
		}
	}
	if e.DataHealth == nil || e.CarNames == nil {
		return
	}
	names, err := e.CarNames(ctx)
	if err != nil {
		e.Log.Warn("notifications: listing cars", "err", err)
		return
	}
	for id := range names {
		h, ok := e.DataHealth(ctx, id)
		if !ok {
			continue
		}
		key := "data_stale:" + itoa(id)
		was, err := e.Store.State(ctx, key)
		if err != nil {
			e.Log.Warn("notifications: reading state", "err", err)
			continue
		}
		switch {
		case h.Stale && was != "1":
			e.setState(ctx, key, "1")
			e.Dispatch(ctx, Event{Type: TypeDataStale, CarID: id, Time: now,
				Data: map[string]any{"hours": h.ThresholdHours, "reason": h.Reason}})
		case !h.Stale && was == "1":
			e.setState(ctx, key, "0")
			e.Dispatch(ctx, Event{Type: TypeDataRecovered, CarID: id, Time: now})
		}
	}
}

// reminderWindow is how long after the reminder time a car that arrives unplugged still gets
// the reminder that evening.
const reminderWindow = 3 * time.Hour

// notPluggedIn is the evening reminder: from not_plugged_in_time in the owner's time
// zone, for reminderWindow, a parked car below not_plugged_in_percent and not plugged in. The
// key makes it once per car and day, across restarts.
func notPluggedIn(carID int32, f map[string]any, now time.Time, st Settings) (Event, bool) {
	local := now.In(st.Location())
	at := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location()).
		Add(time.Duration(st.Params.Get("not_plugged_in_time")) * time.Minute)
	if local.Before(at) || !local.Before(at.Add(reminderWindow)) {
		return Event{}, false
	}
	lvl, ok := f["battery_level"].(int)
	if !ok || lvl >= int(st.Params.Get("not_plugged_in_percent")) || f["plugged_in"] != false || !isParked(f) {
		return Event{}, false
	}
	return Event{
		Type: TypeNotPluggedIn, CarID: carID, Time: now,
		Data: map[string]any{"battery_level": lvl},
		Key:  fmt.Sprintf("not_plugged_in:%d:%s", carID, local.Format(time.DateOnly)),
	}, true
}

// mqttStateKey remembers across restarts that mqtt_lost was sent, so mqtt_recovered follows it.
const mqttStateKey = "mqtt_lost"

// checkMQTT reports a broker connection that stays down for mqtt_lost_minutes, and once when it
// comes back. Every live event depends on MQTT, so without this they would just stop silently.
// A connection that never came up since the server started counts as down too.
func (e *Engine) checkMQTT(ctx context.Context, now time.Time, p Params) {
	if e.MQTTConnected == nil {
		return
	}
	if e.mqttLost == nil {
		v, err := e.Store.State(ctx, mqttStateKey)
		if err != nil {
			e.Log.Warn("notifications: reading state", "err", err)
			return
		}
		lost := v == "1"
		e.mqttLost = &lost
	}
	if e.MQTTConnected() {
		e.mqttDownSince = time.Time{}
		if *e.mqttLost {
			*e.mqttLost = false
			e.setState(ctx, mqttStateKey, "0")
			e.Dispatch(ctx, Event{Type: TypeMQTTRecovered, Time: now})
		}
		return
	}
	if e.mqttDownSince.IsZero() {
		e.mqttDownSince = now
	}
	if !*e.mqttLost && now.Sub(e.mqttDownSince) >= p.Minutes("mqtt_lost_minutes") {
		*e.mqttLost = true
		e.setState(ctx, mqttStateKey, "1")
		e.Dispatch(ctx, Event{Type: TypeMQTTLost, Time: now, Data: map[string]any{"minutes": int(now.Sub(e.mqttDownSince).Minutes())}})
	}
}

func (e *Engine) setState(ctx context.Context, key, value string) {
	if err := e.Store.SetState(ctx, key, value); err != nil {
		e.Log.Warn("notifications: saving state", "err", err)
	}
}

// Dispatch delivers one event to every matching channel and paired device.
func (e *Engine) Dispatch(ctx context.Context, ev Event) { e.dispatch(ctx, ev, 0) }

// dispatch delivers an event, leaving out one channel (skip; 0 for none): channel_failing goes
// everywhere but the failing channel.
func (e *Engine) dispatch(ctx context.Context, ev Event, skip int32) {
	if ev.Type == TypeLiveSession {
		return // live updates have their own path (sendLive): phones only, never channels
	}
	st, err := e.settings(ctx)
	if err != nil {
		e.Log.Warn("notifications: reading settings", "err", err)
		return
	}
	if !st.ForCar(ev.CarID).Enabled(ev.Type) {
		return
	}
	if ev.Key != "" {
		// Keyed events repeat on every observation while true (an update stays available), so
		// remember sent keys in memory too and spare the database a write every few seconds.
		if e.keySeen(ev.Key) {
			return
		}
		first, err := e.Store.MarkSent(ctx, ev.Key)
		if err != nil || !first {
			return
		}
	} else if !e.coolDown(ev) {
		return
	}
	carName := e.carName(ctx, ev.CarID)
	msg := RenderUnits(ev, carName, st.Language, e.units(ctx))
	e.Log.Info("notification", "type", ev.Type, "car_id", ev.CarID)

	var wg sync.WaitGroup
	for _, c := range e.channels(ctx) {
		// Every enabled channel gets every type switched on in the settings.
		if c.ID == skip || !c.Enabled {
			continue
		}
		wg.Go(func() { _ = e.sendChannel(ctx, c, ev, carName, msg) })
	}
	if e.Relay != nil {
		wg.Go(func() {
			if devices := e.devices(ctx); len(devices) > 0 {
				_, _ = e.sendDevices(ctx, devices, ev, msg)
			}
		})
	}
	wg.Wait()
}

func (e *Engine) keySeen(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sentKeys == nil {
		e.sentKeys = map[string]bool{}
	}
	seen := e.sentKeys[key]
	e.sentKeys[key] = true
	return seen
}

func (e *Engine) coolDown(ev Event) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.recent == nil {
		e.recent = map[string]time.Time{}
	}
	k := ev.Type + ":" + itoa(ev.CarID)
	if last, ok := e.recent[k]; ok && ev.Time.Sub(last) < cooldown {
		return false
	}
	e.recent[k] = ev.Time
	return true
}

// CarLabel is how TeslaMate knows a car: the name the owner gave it ("" if none) and its VIN.
type CarLabel struct {
	Name string
	VIN  string
}

// carName is the name a car-specific message starts with: the car's own name whenever
// it has one, even when it is the only car; with several cars an unnamed one goes by its VIN so
// the owner can tell them apart. A single unnamed car gets no prefix (a lone VIN is noise), and
// server-wide events (id 0) never do.
func (e *Engine) carName(ctx context.Context, id int32) string {
	if id == 0 || e.CarNames == nil {
		return ""
	}
	cars, err := e.CarNames(ctx)
	if err != nil {
		return ""
	}
	c := cars[id]
	if c.Name != "" {
		return c.Name
	}
	if len(cars) < 2 {
		return ""
	}
	return c.VIN
}

func (e *Engine) sendChannel(ctx context.Context, c Channel, ev Event, carName string, msg Message) error {
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := e.Sender.Send(sctx, c, ev, carName, msg)
	if err != nil {
		e.Log.Warn("notifications: channel failed", "channel", c.ID, "kind", c.Kind, "err", err)
	}
	if rerr := e.Store.ChannelResult(ctx, c.ID, err); rerr != nil {
		e.Log.Warn("notifications: saving channel result", "err", rerr)
	}
	e.channelResult(ctx, c, err)
	return err
}

// channelResult counts consecutive failures and, at channelFailures, tells the owner through
// every other channel and phone, once per streak.
func (e *Engine) channelResult(ctx context.Context, c Channel, sendErr error) {
	e.mu.Lock()
	if e.failures == nil {
		e.failures, e.failingSent = map[int32]int{}, map[int32]bool{}
	}
	if sendErr == nil {
		delete(e.failures, c.ID)
		delete(e.failingSent, c.ID)
		e.mu.Unlock()
		return
	}
	e.failures[c.ID]++
	fire := e.failures[c.ID] >= channelFailures && !e.failingSent[c.ID]
	if fire {
		e.failingSent[c.ID] = true
	}
	e.mu.Unlock()
	if fire {
		ev := Event{Type: TypeChannelFailing, Time: e.now(), Data: map[string]any{
			"channel": c.Name, "kind": c.Kind, "error": truncateText(sendErr.Error(), 120),
		}}
		// Its own goroutine and context: this runs inside a delivery, maybe for a request.
		go e.dispatch(context.WithoutCancel(ctx), ev, c.ID)
	}
}

func truncateText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// sendDevices encrypts the message for each device and hands the ciphertexts to the relay.
func (e *Engine) sendDevices(ctx context.Context, devices []Device, ev Event, msg Message) (map[string]string, error) {
	return e.sendDevicesWith(ctx, devices, ev, msg, SendOptions{})
}

// sendDevicesWith is sendDevices with push options (collapse key, time to live).
func (e *Engine) sendDevicesWith(ctx context.Context, devices []Device, ev Event, msg Message, opts SendOptions) (map[string]string, error) {
	id := newID()
	payload := PushPayload{ID: id, Type: ev.Type, CarID: ev.CarID, Title: msg.Title, Body: msg.Body, TS: ev.Time.Unix(), Data: ev.Data}
	msgs := make([]RelayMessage, 0, len(devices))
	for _, d := range devices {
		ct, err := SealPayload(d.PublicKey, payload)
		if err != nil {
			e.Log.Warn("notifications: encrypting", "err", err)
			continue
		}
		msgs = append(msgs, RelayMessage{DeviceHandle: d.Handle, Ciphertext: ct})
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	results, err := e.Relay.SendWith(sctx, id, ev.Type, msgs, opts)
	if err != nil {
		e.Log.Warn("notifications: relay failed", "err", err)
		return nil, err
	}
	out := map[string]string{}
	for _, r := range results {
		out[r.DeviceHandle] = r.Status
		switch r.Status {
		case ResultUnregistered, ResultNotLinked:
			// The phone is gone or unpaired at the relay: forget it here too.
			err = e.Store.DeleteDevice(ctx, r.DeviceHandle)
		default:
			err = e.Store.DeviceResult(ctx, r.DeviceHandle, r.Status)
		}
		if err != nil {
			e.Log.Warn("notifications: saving device result", "err", err)
		}
	}
	return out, nil
}

// TestChannel sends a test message to one channel and returns the delivery error.
func (e *Engine) TestChannel(ctx context.Context, c Channel) error {
	st, err := e.Store.Settings(ctx)
	if err != nil {
		return err
	}
	ev := Event{Type: TypeTest, Time: e.now()}
	return e.sendChannel(ctx, c, ev, "", RenderUnits(ev, "", st.Language, e.units(ctx)))
}

// TestDraft sends a test message with channel settings that are not saved (or not saved yet).
// Unlike TestChannel it records nothing: no last result, no failure streak, since the settings
// may never be saved.
func (e *Engine) TestDraft(ctx context.Context, c Channel) error {
	st, err := e.Store.Settings(ctx)
	if err != nil {
		return err
	}
	ev := Event{Type: TypeTest, Time: e.now()}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return e.Sender.Send(sctx, c, ev, "", RenderUnits(ev, "", st.Language, e.units(ctx)))
}

// ErrRelayOff means relay notifications are disabled on this server.
var ErrRelayOff = errors.New("relay notifications are disabled on this server")

// TestDevice sends a test push to one device and returns the relay's result.
func (e *Engine) TestDevice(ctx context.Context, d Device) (string, error) {
	if e.Relay == nil {
		return "", ErrRelayOff
	}
	st, err := e.Store.Settings(ctx)
	if err != nil {
		return "", err
	}
	ev := Event{Type: TypeTest, Time: e.now()}
	res, err := e.sendDevices(ctx, []Device{d}, ev, RenderUnits(ev, "", st.Language, e.units(ctx)))
	if err != nil {
		return "", err
	}
	if s, ok := res[d.Handle]; ok {
		return s, nil
	}
	return ResultFailed, nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func itoa(i int32) string { return strconv.Itoa(int(i)) }
