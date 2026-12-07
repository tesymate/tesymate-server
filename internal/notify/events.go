// Package notify turns TeslaMate data into notification events and delivers them to
// the owner's direct channels and, end-to-end encrypted, through the Tesymate relay
// to paired phones.
//
// Events come from two sources:
//   - the live MQTT state (Detector): charging, locks, windows, tires, car updates, drain;
//   - periodic checks (Engine): Tesymate and TeslaMate releases, stale TeslaMate data.
//
// Everything here runs on the owner's server. The relay only ever sees the event type and
// ciphertext; direct channels never touch Tesymate infrastructure at all.
package notify

import (
	"fmt"
	"math"
	"time"
)

// Event types. The list is open: clients and the relay treat unknown values as Pro-only types
// they cannot configure yet, so new types can be added without breaking older apps.
const (
	TypeChargeFinished     = "charge_finished"            // charging stopped by the owner, a schedule or unplugging
	TypeChargeLimitReached = "charge_limit_reached"       // charging completed at the charge limit
	TypeChargeInterrupted  = "charge_interrupted"         // the charger lost power
	TypeCarUnlocked        = "car_unlocked"               // parked and unlocked for a while, nobody in the car
	TypeWindowOpen         = "window_open"                // parked with a window open for a while
	TypeTirePressureLow    = "tire_pressure_low"          // TPMS warning or below the owner's threshold
	TypeCarUpdateAvailable = "car_update_available"       // a Tesla software update is ready to install
	TypeUnusualDrain       = "unusual_drain"              // battery dropped unusually while parked
	TypeServerUpdate       = "server_update_available"    // New Tesymate server release
	TypeTeslaMateUpdate    = "teslamate_update_available" // New TeslaMate release
	TypeTeslaMateRequired  = "teslamate_update_required"  // TeslaMate older than supported
	TypeDataStale          = "data_stale"                 // TeslaMate recorded nothing for the threshold
	TypeDataRecovered      = "data_recovered"             // Data flows again after data_stale
	TypeMQTTLost           = "mqtt_lost"                  // No MQTT connection for the threshold
	TypeMQTTRecovered      = "mqtt_recovered"             // MQTT connected again after mqtt_lost
	TypeSuperchargerIdle   = "supercharger_idle"          // DC charging ended, the car is still plugged in
	TypeDoorOpen           = "door_open"                  // Parked with a door, the trunk or the frunk open
	TypeBatteryLow         = "battery_low"                // Parked, unplugged and below the owner's level
	TypeCarUpdated         = "car_updated"                // The car's software version changed
	TypeNotPluggedIn       = "not_plugged_in"             // Evening reminder, low battery and unplugged
	// More charging and security events.
	TypeChargeStarted       = "charge_started"          // charging began; starts off
	TypeChargeAlmostDone    = "charge_almost_done"      // charging, the car estimates the threshold or less to the limit
	TypeScheduledChargeMiss = "scheduled_charge_missed" // plugged in, the scheduled start passed, not charging
	TypeChargePortOpen      = "charge_port_open"        // parked with the charge port open and no cable
	TypeClimateLeftOn       = "climate_left_on"         // parked, nobody in, climate on for a while
	TypeCabinHot            = "cabin_hot"               // parked, cabin temperature at or above the threshold
	TypeGeofenceEntered     = "geofence_entered"        // arrived at a TeslaMate geofence; starts off
	TypeGeofenceLeft        = "geofence_left"           // left a TeslaMate geofence; starts off
	TypeSentryChanged       = "sentry_changed"          // Sentry Mode turned on or off; starts off
	// Car and system events.
	TypeTeslaMateUnhealthy = "teslamate_unhealthy" // TeslaMate reports the car unhealthy for 10 minutes
	TypeOdometerMilestone  = "odometer_milestone"  // the odometer passed a multiple of the owner's step
	TypeDriveSummary       = "drive_summary"       // a drive ended; starts off
	TypeWeeklySummary      = "weekly_summary"      // the last seven days, on the owner's day and time; starts off
	TypeDailySummary       = "daily_summary"       // The car's state at the owner's time each day; starts off
	TypeDBUnreachable      = "db_unreachable"      // the database has not answered for 5 minutes
	TypeDBRecovered        = "db_recovered"        // the database answers again after db_unreachable
	TypeAPIKeyCreated      = "api_key_created"     // a new API key exists
	TypePhonePaired        = "phone_paired"        // a phone paired for relay notifications
	TypeServerUpdated      = "server_updated"      // this server started with a new version
	TypeChannelFailing     = "channel_failing"     // a direct channel failed three times in a row
	TypeLiveSession        = "live_session"        // Ongoing charge or drive update for Android phones; never a channel message
	TypeTest               = "test"                // sent from the settings screen; never filtered
)

// Groups order the settings screen.
const (
	GroupCharging = "charging"
	GroupSecurity = "security"
	GroupVehicle  = "vehicle"
	GroupSystem   = "system"
	GroupLive     = "live"
)

// Tier is which relay plan delivers a type. It mirrors the relay's own list (the relay is the
// authority) so the app can label Pro types: Free is what the official Tesla app sends too.
// The server itself sends direct channels for every type; the
// app is where a Free user is kept from turning channels on.
const (
	TierFree = "free"
	TierPro  = "pro"
)

// EventType describes one configurable type.
type EventType struct {
	Type  string
	Group string
	Tier  string
	// Off makes the type start switched off (noisy types such as "charging started"); the
	// owner switches it on. Types are on by default.
	Off bool
	// Server marks server-wide types (releases, database, MQTT, keys, channels): they carry no
	// car, so they follow the general settings only. Every other type can be set per car.
	Server bool
}

// DefaultEnabled reports whether a type starts on.
func DefaultEnabled(t string) bool {
	for _, e := range Catalog {
		if e.Type == t {
			return !e.Off
		}
	}
	return true
}

// Catalog lists the configurable types in display order.
var Catalog = []EventType{
	{Type: TypeChargeStarted, Group: GroupCharging, Tier: TierFree, Off: true},
	{Type: TypeChargeAlmostDone, Group: GroupCharging, Tier: TierPro},
	{Type: TypeChargeFinished, Group: GroupCharging, Tier: TierFree},
	{Type: TypeChargeLimitReached, Group: GroupCharging, Tier: TierFree},
	{Type: TypeChargeInterrupted, Group: GroupCharging, Tier: TierFree},
	{Type: TypeSuperchargerIdle, Group: GroupCharging, Tier: TierFree},
	{Type: TypeNotPluggedIn, Group: GroupCharging, Tier: TierPro},
	{Type: TypeScheduledChargeMiss, Group: GroupCharging, Tier: TierPro},
	{Type: TypeChargePortOpen, Group: GroupCharging, Tier: TierPro},
	{Type: TypeCarUnlocked, Group: GroupSecurity, Tier: TierFree},
	{Type: TypeWindowOpen, Group: GroupSecurity, Tier: TierFree},
	{Type: TypeDoorOpen, Group: GroupSecurity, Tier: TierFree},
	{Type: TypeSentryChanged, Group: GroupSecurity, Tier: TierFree, Off: true},
	{Type: TypeGeofenceEntered, Group: GroupSecurity, Tier: TierPro, Off: true},
	{Type: TypeGeofenceLeft, Group: GroupSecurity, Tier: TierPro, Off: true},
	{Type: TypeTirePressureLow, Group: GroupVehicle, Tier: TierFree},
	{Type: TypeUnusualDrain, Group: GroupVehicle, Tier: TierPro},
	{Type: TypeBatteryLow, Group: GroupVehicle, Tier: TierPro},
	{Type: TypeClimateLeftOn, Group: GroupVehicle, Tier: TierPro},
	{Type: TypeCabinHot, Group: GroupVehicle, Tier: TierFree},
	{Type: TypeCarUpdateAvailable, Group: GroupVehicle, Tier: TierFree},
	{Type: TypeCarUpdated, Group: GroupVehicle, Tier: TierPro},
	{Type: TypeOdometerMilestone, Group: GroupVehicle, Tier: TierPro},
	{Type: TypeDriveSummary, Group: GroupVehicle, Tier: TierPro, Off: true},
	{Type: TypeDailySummary, Group: GroupVehicle, Tier: TierPro, Off: true},
	{Type: TypeWeeklySummary, Group: GroupVehicle, Tier: TierPro, Off: true},
	{Type: TypeDataStale, Group: GroupSystem, Tier: TierPro},
	{Type: TypeDataRecovered, Group: GroupSystem, Tier: TierPro},
	{Type: TypeMQTTLost, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeMQTTRecovered, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeLiveSession, Group: GroupLive, Tier: TierPro},
	{Type: TypeTeslaMateUnhealthy, Group: GroupSystem, Tier: TierPro},
	{Type: TypeDBUnreachable, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeDBRecovered, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeChannelFailing, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeAPIKeyCreated, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypePhonePaired, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeServerUpdated, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeServerUpdate, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeTeslaMateUpdate, Group: GroupSystem, Tier: TierPro, Server: true},
	{Type: TypeTeslaMateRequired, Group: GroupSystem, Tier: TierPro, Server: true},
}

// PerCar reports whether a type can be set per car: every catalog type that is not
// server-wide. Unknown types are not.
func PerCar(t string) bool {
	for _, e := range Catalog {
		if e.Type == t {
			return !e.Server
		}
	}
	return false
}

// PerCarParam reports whether a threshold can be set per car: it belongs to a per-car type.
func PerCarParam(key string) bool {
	d, ok := ParamDefFor(key)
	return ok && PerCar(d.Type)
}

// Known reports whether t is in the catalog.
func Known(t string) bool {
	for _, e := range Catalog {
		if e.Type == t {
			return true
		}
	}
	return false
}

// Event is one occurrence. CarID is 0 for server-wide events (releases).
type Event struct {
	Type  string
	CarID int32
	Time  time.Time
	// Data carries the values the message mentions (battery_level, version, wheels, …). It is
	// also sent to webhooks and inside encrypted pushes, so keep it free of secrets.
	Data map[string]any
	// Key, when set, makes the event fire at most once for good: the engine remembers sent
	// keys in the database (for example "car_update:1:2026.44.1").
	Key string
}

// ParamDef describes one owner-set threshold. GET /v1/notifications lists the
// definitions so the app draws every threshold from them: a newer server adds thresholds
// without an app update.
type ParamDef struct {
	Key     string  // stored and sent under this name
	Type    string  // the event type it belongs to
	Unit    string  // open list: min, percent, bar, km, h, celsius, clock (minutes after midnight), weekday (1 Monday … 7 Sunday)
	Integer bool    // whole numbers only
	Min     float64 // inclusive
	Max     float64 // inclusive
	Step    float64
	Default float64
	// Off, when set, is the value that turns the threshold off (tire pressure 0: only the
	// car's own warning).
	Off *float64
	// FormerMax, when set, is a higher maximum this threshold had before. A saved
	// value up to it reads as Max instead of the default. Internal: not sent to the app.
	FormerMax float64
}

func off(v float64) *float64 { return &v }

// ParamDefs lists the thresholds in display order.
var ParamDefs = []ParamDef{
	{Key: "charge_almost_done_minutes", Type: TypeChargeAlmostDone, Unit: "min", Integer: true, Min: 5, Max: 120, Step: 5, Default: 15},
	{Key: "unlocked_minutes", Type: TypeCarUnlocked, Unit: "min", Integer: true, Min: 1, Max: 240, Step: 1, Default: 10},
	{Key: "window_open_minutes", Type: TypeWindowOpen, Unit: "min", Integer: true, Min: 1, Max: 240, Step: 1, Default: 10},
	{Key: "door_open_minutes", Type: TypeDoorOpen, Unit: "min", Integer: true, Min: 1, Max: 240, Step: 1, Default: 10},
	{Key: "tire_pressure_min_bar", Type: TypeTirePressureLow, Unit: "bar", Min: 0, Max: 5, Step: 0.1, Default: 0, Off: off(0)},
	{Key: "drain_percent", Type: TypeUnusualDrain, Unit: "percent", Integer: true, Min: 1, Max: 50, Step: 1, Default: 5},
	{Key: "battery_low_percent", Type: TypeBatteryLow, Unit: "percent", Integer: true, Min: 5, Max: 50, Step: 1, Default: 20, FormerMax: 80},
	{Key: "battery_low_range_km", Type: TypeBatteryLow, Unit: "km", Integer: true, Min: 0, Max: 190, Step: 5, Default: 0, Off: off(0), FormerMax: 300}, // Cut like the percent (50/80)
	{Key: "not_plugged_in_percent", Type: TypeNotPluggedIn, Unit: "percent", Integer: true, Min: 10, Max: 50, Step: 5, Default: 50},                    // "below 100 %" fired every evening
	{Key: "not_plugged_in_time", Type: TypeNotPluggedIn, Unit: "clock", Integer: true, Min: 0, Max: 1435, Step: 5, Default: 21 * 60},
	{Key: "scheduled_charge_minutes", Type: TypeScheduledChargeMiss, Unit: "min", Integer: true, Min: 5, Max: 120, Step: 5, Default: 15},
	{Key: "charge_port_open_minutes", Type: TypeChargePortOpen, Unit: "min", Integer: true, Min: 1, Max: 240, Step: 1, Default: 10},
	{Key: "climate_on_minutes", Type: TypeClimateLeftOn, Unit: "min", Integer: true, Min: 10, Max: 480, Step: 5, Default: 30},
	{Key: "cabin_hot_celsius", Type: TypeCabinHot, Unit: "celsius", Integer: true, Min: 30, Max: 70, Step: 1, Default: 45},
	{Key: "supercharger_idle_minutes", Type: TypeSuperchargerIdle, Unit: "min", Integer: true, Min: 1, Max: 60, Step: 1, Default: 5},
	{Key: "odometer_every_km", Type: TypeOdometerMilestone, Unit: "km", Integer: true, Min: 100, Max: 1000000, Step: 100, Default: 10000}, // any whole km the owner types
	{Key: "daily_summary_time", Type: TypeDailySummary, Unit: "clock", Integer: true, Min: 0, Max: 1435, Step: 5, Default: 8 * 60},
	{Key: "weekly_summary_day", Type: TypeWeeklySummary, Unit: "weekday", Integer: true, Min: 1, Max: 7, Step: 1, Default: 1},
	{Key: "weekly_summary_time", Type: TypeWeeklySummary, Unit: "clock", Integer: true, Min: 0, Max: 1435, Step: 5, Default: 9 * 60}, // clock times: any 5 minutes up to 23:55
	{Key: "mqtt_lost_minutes", Type: TypeMQTTLost, Unit: "min", Integer: true, Min: 5, Max: 240, Step: 5, Default: 15},
}

// ParamDefFor returns the definition of a key.
func ParamDefFor(key string) (ParamDef, bool) {
	for _, d := range ParamDefs {
		if d.Key == key {
			return d, true
		}
	}
	return ParamDef{}, false
}

// Params are the owner's thresholds by key. Missing or out-of-range values mean "use the
// default": settings saved by older servers stored 0 for fields never set. The exception is a
// value saved before the maximum was lowered (up to FormerMax): it reads as the new maximum,
// the closest the owner can still have.
type Params map[string]float64

// Get returns the threshold for key, or its default.
func (p Params) Get(key string) float64 {
	d, ok := ParamDefFor(key)
	if !ok {
		return 0
	}
	v, ok := p[key]
	switch {
	case !ok || v < d.Min:
		return d.Default
	case v > d.Max && v <= d.FormerMax:
		return d.Max
	case v > d.Max:
		return d.Default
	}
	return v
}

// Minutes returns a minute threshold as a duration.
func (p Params) Minutes(key string) time.Duration {
	return time.Duration(p.Get(key) * float64(time.Minute))
}

// Merge validates the given values and applies them over p. Keys this server does not know
// (from a newer app) are ignored rather than rejected.
func (p Params) Merge(in map[string]float64) (Params, string) {
	out := Params{}
	for k, v := range p {
		out[k] = v
	}
	for k, v := range in {
		d, ok := ParamDefFor(k)
		if !ok {
			continue
		}
		if v < d.Min || v > d.Max {
			return nil, fmt.Sprintf("%s must be between %s and %s", k, trimFloat(d.Min), trimFloat(d.Max))
		}
		if d.Integer && v != math.Trunc(v) {
			return nil, k + " must be a whole number"
		}
		out[k] = v
	}
	return out, ""
}
