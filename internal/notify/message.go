package notify

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"path"
	"sort"
	"strings"
)

// Languages the server writes messages in, from texts/<lang>.json (English first). Messages are
// rendered here, not on the phone, so direct channels (Telegram, ntfy, …) and the iOS
// notification extension can show them as is. The app saves its own language in the
// notification settings; the settings response lists these so newer apps know what to send.
var Languages []string

// Message is the human-readable form of an event.
type Message struct {
	Title string
	Body  string
}

type texts struct {
	title, body string // fmt templates; body gets the values listed in renderers
}

// langFile is one texts/<lang>.json. Templates are fmt strings; a translation may reorder the
// values with explicit indexes (%[2]d), and TestTranslationsMatchEnglish checks that each one
// takes the same values as the English text.
type langFile struct {
	Types  map[string]struct{ Title, Body string } `json:"types"`
	Extra  map[string]string                       `json:"extra"`
	Params map[string]string                       `json:"params"`
}

//go:embed texts/*.json
var textFiles embed.FS

var (
	catalogTexts = map[string]map[string]texts{}
	extraTexts   = map[string]map[string]string{} // fragments joined into bodies
	// paramLabels name the thresholds in the settings screen. The app has its own
	// translations for the keys it knows and falls back to these for keys added later.
	paramLabels = map[string]map[string]string{}
)

func init() {
	files, err := fs.Glob(textFiles, "texts/*.json")
	if err != nil {
		panic(err)
	}
	for _, f := range files {
		b, err := textFiles.ReadFile(f)
		if err != nil {
			panic(err)
		}
		var lf langFile
		if err := json.Unmarshal(b, &lf); err != nil {
			panic(fmt.Sprintf("notify: %s: %v", f, err))
		}
		lang := strings.TrimSuffix(path.Base(f), ".json")
		ts := make(map[string]texts, len(lf.Types))
		for k, v := range lf.Types {
			ts[k] = texts{v.Title, v.Body}
		}
		catalogTexts[lang], extraTexts[lang], paramLabels[lang] = ts, lf.Extra, lf.Params
		Languages = append(Languages, lang)
	}
	sort.Slice(Languages, func(i, j int) bool {
		if (Languages[i] == "en") != (Languages[j] == "en") {
			return Languages[i] == "en"
		}
		return Languages[i] < Languages[j]
	})
}

// ParamLabel names a threshold in lang.
func ParamLabel(key, lang string) string {
	if l, ok := paramLabels[lang][key]; ok {
		return l
	}
	if l, ok := paramLabels["en"][key]; ok {
		return l
	}
	return key
}

// TypeLabel names an event type in lang: its message title.
func TypeLabel(typ, lang string) string {
	if _, ok := catalogTexts[lang]; !ok {
		lang = "en"
	}
	if t, ok := catalogTexts[lang][typ]; ok {
		return t.title
	}
	return typ
}

// Units are the display units for values in messages, read from TeslaMate's settings
// . The zero value writes km, °C and bar: values arrive in those.
type Units struct {
	Length      string // "km" or "mi"; anything else means km
	Temperature string // "C" or "F"; anything else means °C
	Pressure    string // "bar" or "psi"; anything else means bar
}

// psiPerBar converts bar, the unit the live state carries, to psi.
const psiPerBar = 14.5038

// kmPerMile converts kilometers, the unit TeslaMate stores, to miles.
const kmPerMile = 1.609344

// pressureText writes a tire pressure in the owner's unit: psi whole like the car's own screen,
// bar to one decimal.
func pressureText(bar float64, u Units) string {
	if u.Pressure == "psi" {
		return fmt.Sprintf("%.0f psi", bar*psiPerBar)
	}
	return fmt.Sprintf("%.1f bar", bar)
}

// lengthIn converts a distance in km to the owner's unit and names that unit.
func lengthIn(km float64, u Units) (float64, string) {
	if u.Length == "mi" {
		return km / kmPerMile, "mi"
	}
	return km, "km"
}

// distanceText writes a distance with at most one decimal ("12.3 km", "7.6 mi").
func distanceText(km float64, u Units) string {
	v, unit := lengthIn(km, u)
	return trimFloat(v) + " " + unit
}

// speedText writes a whole speed in the owner's unit ("52 km/h", "32 mph").
func speedText(kmh float64, u Units) string {
	if u.Length == "mi" {
		return fmt.Sprintf("%d mph", int(math.Round(kmh/kmPerMile)))
	}
	return fmt.Sprintf("%d km/h", int(math.Round(kmh)))
}

// wholeDistanceText writes a whole distance, with sep between thousands when sep is set
// ("120,000 km"); pass "" for none.
func wholeDistanceText(km float64, u Units, sep string) string {
	v, unit := lengthIn(km, u)
	n := int(math.Round(v))
	if sep == "" {
		return fmt.Sprintf("%d %s", n, unit)
	}
	return groupThousands(n, sep) + " " + unit
}

// temperatureText writes a temperature in the owner's unit: °F whole like the app, °C with at
// most one decimal.
func temperatureText(c float64, u Units) string {
	if u.Temperature == "F" {
		return fmt.Sprintf("%.0f °F", c*1.8+32)
	}
	return trimFloat(c) + " °C"
}

// Render writes the message for an event in km, °C and bar. carName prefixes the title ("Red:
// Charging complete"); the engine passes the car's name, or "" to leave it out.
func Render(ev Event, carName, lang string) Message {
	return RenderUnits(ev, carName, lang, Units{})
}

// RenderUnits is Render with the owner's display units.
func RenderUnits(ev Event, carName, lang string, u Units) Message {
	if _, ok := catalogTexts[lang]; !ok {
		lang = "en"
	}
	t, ok := catalogTexts[lang][ev.Type]
	if !ok {
		// A type this build has no text for: still say something useful.
		return Message{Title: "Tesymate", Body: ev.Type}
	}
	x := extraTexts[lang]
	d := ev.Data
	var body string
	switch ev.Type {
	case TypeChargeFinished, TypeChargeLimitReached, TypeChargeInterrupted:
		level := percentText(d["battery_level"], x)
		details := chargeEndLines(d, x)
		added := ""
		if v, ok := num(d["charge_energy_added_kwh"]); ok && v > 0 && details == "" {
			added = fmt.Sprintf(x["added"], v)
		}
		body = fmt.Sprintf(t.body, level, added) + details
	case TypeCarUnlocked, TypeWindowOpen, TypeMQTTLost:
		m, _ := num(d["minutes"])
		body = fmt.Sprintf(t.body, int(m))
	case TypeDoorOpen:
		m, _ := num(d["minutes"])
		var names []string
		for _, part := range strs(d["parts"]) {
			if n := x[part]; n != "" {
				names = append(names, n)
			} else {
				names = append(names, part)
			}
		}
		body = fmt.Sprintf(t.body, int(m), strings.Join(names, ", "))
	case TypeChargeStarted:
		limit := ""
		if l, ok := num(d["charge_limit_soc"]); ok {
			limit = fmt.Sprintf(x["limit"], int(l))
		}
		body = fmt.Sprintf(t.body, percentText(d["battery_level"], x), limit)
	case TypeChargeAlmostDone:
		m, _ := num(d["minutes"])
		body = fmt.Sprintf(t.body, int(m), percentText(d["charge_limit_soc"], x), percentText(d["battery_level"], x))
	case TypeScheduledChargeMiss, TypeChargePortOpen, TypeClimateLeftOn:
		m, _ := num(d["minutes"])
		body = fmt.Sprintf(t.body, int(m))
	case TypeCabinHot:
		c, _ := num(d["inside_temp_c"])
		body = fmt.Sprintf(t.body, temperatureText(c, u))
	case TypeGeofenceEntered, TypeGeofenceLeft:
		g, _ := d["geofence"].(string)
		body = fmt.Sprintf(t.body, g)
	case TypeSentryChanged:
		body = x["sentryOff"]
		if d["on"] == true {
			body = x["sentryOn"]
		}
	case TypeTeslaMateUnhealthy, TypeDBUnreachable:
		m, _ := num(d["minutes"])
		body = fmt.Sprintf(t.body, int(m))
	case TypeOdometerMilestone:
		km, _ := num(d["km"])
		body = fmt.Sprintf(t.body, wholeDistanceText(km, u, x["thousands"]))
	case TypeDriveSummary:
		km, _ := num(d["distance_km"])
		m, _ := num(d["minutes"])
		extra := ""
		if v, ok := num(d["avg_speed_kmh"]); ok && v > 0 {
			extra += fmt.Sprintf(x["avgSpeed"], speedText(v, u))
		}
		if kwh, ok := num(d["energy_used_kwh"]); ok && kwh > 0 {
			extra += fmt.Sprintf(x["energyUsed"], trimFloat(kwh))
		}
		if p, ok := num(d["battery_used_percent"]); ok && p > 0 {
			extra += fmt.Sprintf(x["used"], int(p))
		}
		body = fmt.Sprintf(t.body, distanceText(km, u), int(m), extra)
	case TypeWeeklySummary:
		body = fmt.Sprintf(t.body, renderWeekly(d, x, u))
	case TypeDailySummary:
		body = renderDaily(d, x, u)
	case TypeAPIKeyCreated:
		name, _ := d["name"].(string)
		body = fmt.Sprintf(t.body, name)
	case TypePhonePaired:
		name, _ := d["name"].(string)
		if name == "" {
			name = x["aPhone"]
		}
		body = fmt.Sprintf(t.body, name)
	case TypeServerUpdated:
		from, _ := d["from"].(string)
		to, _ := d["to"].(string)
		body = fmt.Sprintf(t.body, to, from)
	case TypeChannelFailing:
		ch, _ := d["channel"].(string)
		kind, _ := d["kind"].(string)
		e, _ := d["error"].(string)
		body = fmt.Sprintf(t.body, ch, kind, e)
	case TypeNotPluggedIn:
		lvl, _ := num(d["battery_level"])
		body = fmt.Sprintf(t.body, int(lvl))
	case TypeBatteryLow:
		lvl, _ := num(d["battery_level"])
		rng := ""
		if r, ok := num(d["rated_range_km"]); ok {
			rng = fmt.Sprintf(x["range"], wholeDistanceText(r, u, ""))
		}
		body = fmt.Sprintf(t.body, int(lvl), rng)
	case TypeCarUpdated:
		from, _ := d["from"].(string)
		to, _ := d["to"].(string)
		body = fmt.Sprintf(t.body, shortVersion(from), shortVersion(to))
	case TypeSuperchargerIdle:
		m, _ := num(d["minutes"])
		at := ""
		if g, _ := d["geofence"].(string); g != "" {
			at = fmt.Sprintf(x["at"], g)
		}
		body = fmt.Sprintf(t.body, int(m), at)
	case TypeTirePressureLow:
		var names []string
		for _, w := range strs(d["wheels"]) {
			name := x[w]
			if name == "" {
				name = w
			}
			if p, ok := num(mapAny(d["pressure_bar"])[w]); ok {
				name += " " + pressureText(p, u)
			}
			names = append(names, name)
		}
		body = fmt.Sprintf(t.body, strings.Join(names, ", "))
	case TypeUnusualDrain:
		drop, _ := num(d["drop_percent"])
		hours, _ := num(d["hours"])
		level, _ := num(d["battery_level"])
		sentry := ""
		if d["sentry_mode"] == true {
			sentry = x["sentry"]
		}
		body = fmt.Sprintf(t.body, int(drop), trimFloat(hours), int(level), sentry)
	case TypeCarUpdateAvailable, TypeServerUpdate, TypeTeslaMateUpdate, TypeTeslaMateRequired:
		v, _ := d["version"].(string)
		if v == "" {
			v = "?"
		}
		body = fmt.Sprintf(t.body, v)
	case TypeDataStale:
		h, _ := num(d["hours"])
		body = fmt.Sprintf(t.body, int(h))
	default:
		body = t.body
	}
	title := t.title
	if carName != "" {
		title = carName + ": " + title
	}
	return Message{Title: title, Body: body}
}

// groupThousands writes 120000 as "120,000" or "120.000".
func groupThousands(n int, sep string) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + sep + s[i:]
	}
	return s
}

// percentText writes a percentage the way the language does ("80%", "%80"); "unknown" if missing.
func percentText(v any, x map[string]string) string {
	n, ok := num(v)
	if !ok {
		return x["unknown"]
	}
	return fmt.Sprintf(x["pct"], int(n))
}

// shortVersion drops the build hash TeslaMate appends ("2026.44.1 a1b2c3" → "2026.44.1").
func shortVersion(v string) string {
	if f := strings.Fields(v); len(f) > 0 {
		return f[0]
	}
	return "?"
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func strs(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, x := range s {
			if str, ok := x.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

func mapAny(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.1f", f)
	return strings.TrimSuffix(s, ".0")
}

// chargeEndLines are the icon lines under a charge-end message when the server found the
// charging process, "" otherwise:
//
//	🔋 45% → 80% · +24.3 kWh
//	⏱ 01:25 · 🕒 14:05 – 15:30
//	📊 efficiency 92%
//
// The icons are the same in every language, like daily_summary; a value missing from the data
// is left out.
func chargeEndLines(d map[string]any, x map[string]string) string {
	if _, ok := num(d["charge_id"]); !ok {
		return ""
	}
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

	battery := ""
	if _, ok := num(d["battery_level"]); ok {
		battery = icBattery + " " + percentText(d["battery_level"], x)
		if _, ok := num(d["start_battery_level"]); ok {
			battery = icBattery + " " + percentText(d["start_battery_level"], x) + " → " + percentText(d["battery_level"], x)
		}
	}
	added := ""
	if v, ok := num(d["charge_energy_added_kwh"]); ok && v > 0 {
		added = "+" + fmt.Sprintf("%.1f", v) + " kWh"
		if battery == "" {
			added = icBattery + " " + added
		}
	}
	add(battery, added)

	duration := ""
	if m, ok := num(d["duration_minutes"]); ok && m >= 0 {
		duration = fmt.Sprintf("%s %02d:%02d", icDuration, int(m)/60, int(m)%60)
	}
	span := ""
	from, _ := d["started_clock"].(string)
	to, _ := d["ended_clock"].(string)
	if from != "" && to != "" {
		span = icClock + " " + from + " – " + to
	}
	add(duration, span)

	if p, ok := num(d["efficiency_percent"]); ok && p > 0 {
		add(icEfficiency + " " + fmt.Sprintf(x["efficiency"], percentText(p, x)))
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n" + strings.Join(lines, "\n")
}

// Icons of the charge-end lines, next to the daily summary's.
const (
	icDuration   = "⏱"
	icClock      = "🕒"
	icEfficiency = "📊"
)
