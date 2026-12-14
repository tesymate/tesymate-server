package live

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type kind int

const (
	kString kind = iota
	kInt
	kFloat
	kBool
	kTime
	kLocation
	kRoute
)

type field struct {
	key  string
	kind kind
}

const kmPerMile = 1.609344

// topics maps TeslaMate topic names (teslamate/cars/<id>/<name>) to CarState fields.
// Keys of the form "<group>.<member>" are folded into an object field by the hub
// (for example tpms_bar.fl). See https://docs.teslamate.org/docs/integrations/mqtt.
var topics = map[string]field{
	// identity and status
	"state": {"state", kString}, "since": {"since", kTime}, "healthy": {"healthy", kBool},
	"is_user_present": {"is_user_present", kBool},

	// battery and charging
	"battery_level": {"battery_level", kInt}, "usable_battery_level": {"usable_battery_level", kInt},
	"rated_battery_range_km": {"rated_range_km", kFloat}, "est_battery_range_km": {"est_range_km", kFloat},
	"ideal_battery_range_km": {"ideal_range_km", kFloat},
	"charge_limit_soc":       {"charge_limit_soc", kInt}, "plugged_in": {"plugged_in", kBool},
	"charging_state": {"charging_state", kString}, "charger_power": {"charger_power_kw", kFloat},
	"charge_energy_added": {"charge_energy_added_kwh", kFloat},
	"time_to_full_charge": {"time_to_full_charge_h", kFloat},
	"charger_voltage":     {"charger_voltage_v", kInt}, "charger_actual_current": {"charger_current_a", kInt},
	"charger_phases":         {"charger_phases", kInt},
	"charge_current_request": {"charge_current_request_a", kInt}, "charge_current_request_max": {"charge_current_request_max_a", kInt},
	"charge_port_door_open":         {"charge_port_door_open", kBool},
	"scheduled_charging_start_time": {"scheduled_charging_start_time", kTime},

	// location and driving; latitude/longitude are deprecated upstream in favor of location
	"location": {"location", kLocation}, "latitude": {"latitude", kFloat}, "longitude": {"longitude", kFloat},
	"geofence": {"geofence", kString}, "heading": {"heading", kInt}, "speed": {"speed_kmh", kInt},
	"elevation": {"elevation_m", kInt}, "power": {"power_kw", kFloat}, "shift_state": {"shift_state", kString},
	"odometer": {"odometer_km", kFloat}, "active_route": {"active_route", kRoute},

	// security, doors and windows
	"locked": {"locked", kBool}, "sentry_mode": {"sentry_mode", kBool},
	"doors_open": {"doors_open", kBool}, "windows_open": {"windows_open", kBool},
	"trunk_open": {"trunk_open", kBool}, "frunk_open": {"frunk_open", kBool},
	"driver_front_door_open":      {"doors.driver_front", kBool},
	"driver_rear_door_open":       {"doors.driver_rear", kBool},
	"passenger_front_door_open":   {"doors.passenger_front", kBool},
	"passenger_rear_door_open":    {"doors.passenger_rear", kBool},
	"driver_front_window_open":    {"windows.driver_front", kBool},
	"driver_rear_window_open":     {"windows.driver_rear", kBool},
	"passenger_front_window_open": {"windows.passenger_front", kBool},
	"passenger_rear_window_open":  {"windows.passenger_rear", kBool},

	// climate
	"is_climate_on": {"is_climate_on", kBool}, "is_preconditioning": {"is_preconditioning", kBool},
	"inside_temp": {"inside_temp_c", kFloat}, "outside_temp": {"outside_temp_c", kFloat},

	// tires
	"tpms_pressure_fl": {"tpms_bar.fl", kFloat}, "tpms_pressure_fr": {"tpms_bar.fr", kFloat},
	"tpms_pressure_rl": {"tpms_bar.rl", kFloat}, "tpms_pressure_rr": {"tpms_bar.rr", kFloat},
	"tpms_soft_warning_fl": {"tpms_soft_warning.fl", kBool}, "tpms_soft_warning_fr": {"tpms_soft_warning.fr", kBool},
	"tpms_soft_warning_rl": {"tpms_soft_warning.rl", kBool}, "tpms_soft_warning_rr": {"tpms_soft_warning.rr", kBool},

	// software
	"version": {"software_version", kString}, "update_available": {"update_available", kBool},
	"update_version": {"update_version", kString},
	"download_perc":  {"update_download_percent", kInt}, "install_perc": {"update_install_percent", kInt},
}

func parse(k kind, payload string) (any, bool) {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		return nil, true // TeslaMate publishes an empty payload to clear a value
	}
	switch k {
	case kInt:
		f, err := strconv.ParseFloat(payload, 64)
		return int(f), err == nil
	case kFloat:
		f, err := strconv.ParseFloat(payload, 64)
		return f, err == nil
	case kBool:
		b, err := strconv.ParseBool(payload)
		return b, err == nil
	case kTime:
		t, err := time.Parse(time.RFC3339Nano, payload)
		return t.UTC(), err == nil
	case kLocation:
		var l struct {
			Latitude  *float64 `json:"latitude"`
			Longitude *float64 `json:"longitude"`
		}
		if err := json.Unmarshal([]byte(payload), &l); err != nil || l.Latitude == nil || l.Longitude == nil {
			return nil, false
		}
		return map[string]float64{"latitude": *l.Latitude, "longitude": *l.Longitude}, true
	case kRoute:
		return parseRoute(payload)
	default:
		return payload, true
	}
}

// parseRoute converts TeslaMate's active_route JSON. Without navigation TeslaMate publishes only
// an error message; that becomes nil so clients can simply check for a route.
func parseRoute(payload string) (any, bool) {
	var r struct {
		Destination         string   `json:"destination"`
		EnergyAtArrival     *float64 `json:"energy_at_arrival"`
		MilesToArrival      *float64 `json:"miles_to_arrival"`
		MinutesToArrival    *float64 `json:"minutes_to_arrival"`
		TrafficMinutesDelay *float64 `json:"traffic_minutes_delay"`
		Location            *struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		} `json:"location"`
		Error *string `json:"error"`
	}
	if err := json.Unmarshal([]byte(payload), &r); err != nil {
		return nil, false
	}
	if (r.Error != nil && *r.Error != "") || r.Destination == "" {
		return nil, true
	}
	out := map[string]any{
		"destination":               r.Destination,
		"minutes_to_arrival":        r.MinutesToArrival,
		"energy_at_arrival_percent": r.EnergyAtArrival,
		"traffic_delay_min":         r.TrafficMinutesDelay,
		"distance_to_arrival_km":    nil,
		"location":                  nil,
	}
	if r.MilesToArrival != nil {
		out["distance_to_arrival_km"] = *r.MilesToArrival * kmPerMile
	}
	if r.Location != nil {
		out["location"] = map[string]float64{"latitude": r.Location.Latitude, "longitude": r.Location.Longitude}
	}
	return out, true
}

// HandleMessage applies one live MQTT message to the hub. Exported for tests.
func (h *Hub) HandleMessage(topic, payload string) { h.HandleMQTT(topic, payload, false) }

// HandleMQTT applies one MQTT message to the hub. Retained messages (the broker replaying the
// last values on subscribe) update the state but do not count as a heartbeat.
func (h *Hub) HandleMQTT(topic, payload string, retained bool) {
	// teslamate[/<namespace>]/cars/<id>/<name>
	parts := strings.Split(topic, "/")
	if len(parts) < 4 || parts[len(parts)-3] != "cars" {
		return
	}
	id, err := strconv.ParseInt(parts[len(parts)-2], 10, 32)
	if err != nil {
		return
	}
	if !retained {
		h.Seen(int32(id))
	}
	f, ok := topics[parts[len(parts)-1]]
	if !ok {
		return
	}
	v, ok := parse(f.kind, payload)
	if !ok {
		return
	}
	if v == nil && keepOnClear[f.key] {
		return
	}
	h.Set(int32(id), f.key, v)
}

// keepOnClear are fields whose last value is kept when TeslaMate clears them with an empty
// payload. TeslaMate publishes only on change, and clears charge_limit_soc when an API call
// returns no charge state (Tesla API timeouts); the limit then stayed unknown until the next
// change, and the charge notification lost its battery bar. A real new limit still replaces it.
var keepOnClear = map[string]bool{"charge_limit_soc": true}

type MQTTConfig struct {
	Host, Username, Password, Namespace string
	Port                                int
	TLS                                 bool
}

// MQTT is a connected subscriber. Connected reports broker reachability for /v1/health.
type MQTT struct {
	client    mqtt.Client
	connected atomic.Bool
}

func (m *MQTT) Connected() bool { return m != nil && m.connected.Load() }

func (m *MQTT) Close() {
	if m != nil {
		m.client.Disconnect(250)
	}
}

func Connect(cfg MQTTConfig, hub *Hub, log *slog.Logger) *MQTT {
	m := &MQTT{}
	scheme := "tcp"
	if cfg.TLS {
		scheme = "ssl"
	}
	topic := "teslamate/cars/+/+"
	if cfg.Namespace != "" {
		topic = fmt.Sprintf("teslamate/%s/cars/+/+", cfg.Namespace)
	}

	opts := mqtt.NewClientOptions().
		AddBroker(fmt.Sprintf("%s://%s:%d", scheme, cfg.Host, cfg.Port)).
		SetClientID(fmt.Sprintf("tesymate-%d", time.Now().UnixNano())).
		SetUsername(cfg.Username).SetPassword(cfg.Password).
		SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(5 * time.Second).
		SetMaxReconnectInterval(time.Minute).
		SetOnConnectHandler(func(c mqtt.Client) {
			m.connected.Store(true)
			log.Info("mqtt connected", "topic", topic)
			// Retained messages give us the full current state immediately.
			tok := c.Subscribe(topic, 0, func(_ mqtt.Client, msg mqtt.Message) {
				log.Debug("mqtt message", "topic", msg.Topic())
				hub.HandleMQTT(msg.Topic(), string(msg.Payload()), msg.Retained())
			})
			go func() {
				if tok.WaitTimeout(10*time.Second) && tok.Error() != nil {
					log.Error("mqtt subscribe failed", "topic", topic, "err", tok.Error())
				}
			}()
		}).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			m.connected.Store(false)
			log.Warn("mqtt connection lost", "err", err)
		})
	if cfg.TLS {
		opts.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	m.client = mqtt.NewClient(opts)
	m.client.Connect() // non-blocking with ConnectRetry; state is reported via handlers
	return m
}
