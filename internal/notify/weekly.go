package notify

import (
	"fmt"
	"strings"
)

// renderWeekly writes weekly_summary as icon lines, like daily_summary:
//
//	🚗 12 drives · 1,432 km · ⏱ 18:40
//	⚡ 230.4 kWh used · 161 Wh/km
//	🔌 3 charges · +70.2 kWh · 📊 efficiency 92%
//
// The icons are the same in every language. The drive lines are left out in a week without
// drives, the charge line is always there, and a week without drives or charges says so in one
// sentence.
func renderWeekly(d map[string]any, x map[string]string, u Units) string {
	drives, _ := num(d["drives"])
	charges, _ := num(d["charges"])
	km, _ := num(d["distance_km"])
	if drives <= 0 && charges <= 0 {
		return x["wNone"]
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

	if drives > 0 {
		duration := ""
		if m, ok := num(d["duration_minutes"]); ok && m > 0 {
			duration = fmt.Sprintf("%s %02d:%02d", icDuration, int(m)/60, int(m)%60)
		}
		add(icDrive+" "+plural(x, "wDrive", int(drives)), wholeDistanceText(km, u, x["thousands"]), duration)

		used, rate := "", ""
		if kwh, ok := num(d["energy_used_kwh"]); ok && kwh > 0 {
			used = icCharging + " " + fmt.Sprintf(x["wUsed"], trimFloat(kwh))
		}
		if wh, ok := num(d["wh_per_km"]); ok && wh > 0 {
			if u.Length == "mi" {
				rate = fmt.Sprintf("%.0f Wh/mi", wh*kmPerMile)
			} else {
				rate = fmt.Sprintf("%.0f Wh/km", wh)
			}
			if used == "" {
				rate = icCharging + " " + rate
			}
		}
		add(used, rate)
	}

	// The charge line is always there, also for a week without charges ("0 charges · +0 kWh"),
	// so the owner sees how often the car was charged and how much went in.
	added, _ := num(d["energy_added_kwh"])
	eff := ""
	if p, ok := num(d["charging_efficiency_percent"]); ok && p > 0 && charges > 0 {
		eff = icEfficiency + " " + fmt.Sprintf(x["efficiency"], percentText(p, x))
	}
	add(icPlug+" "+plural(x, "wCharge", int(charges)), "+"+trimFloat(max(added, 0))+" kWh", eff)
	return strings.Join(lines, "\n")
}

// plural picks key (one) or key+"s" (any other count) and fills in n.
func plural(x map[string]string, key string, n int) string {
	if n != 1 {
		key += "s"
	}
	return fmt.Sprintf(x[key], n)
}

// Icons of the weekly summary, next to the daily summary's.
const icDrive = "🚗"
