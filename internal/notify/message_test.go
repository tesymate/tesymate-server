package notify

import (
	"strings"
	"testing"
)

func TestRenderEveryCatalogTypeInEveryLanguage(t *testing.T) {
	for _, lang := range Languages {
		for _, et := range append(Catalog, EventType{Type: TypeTest}) {
			m := Render(Event{Type: et.Type, Data: map[string]any{}}, "", lang)
			if m.Title == "" || m.Body == "" || strings.Contains(m.Body, "%!") {
				t.Errorf("%s/%s: %+v", lang, et.Type, m)
			}
		}
	}
}

func TestRenderValues(t *testing.T) {
	m := Render(Event{Type: TypeChargeLimitReached, Data: map[string]any{"battery_level": 80, "charge_energy_added_kwh": 41.24}}, "Kırmızı", "tr")
	if m.Title != "Kırmızı: Şarj tamamlandı" || m.Body != "Şarj sınırına ulaşıldı: %80. 41.2 kWh eklendi." {
		t.Errorf("%+v", m)
	}
	m = Render(Event{Type: TypeTirePressureLow, Data: map[string]any{"wheels": []string{"fl", "rr"}, "pressure_bar": map[string]any{"rr": 2.31}}}, "", "en")
	if m.Body != "Check the tire pressure: front left, rear right 2.3 bar." {
		t.Errorf("%+v", m)
	}
	m = Render(Event{Type: TypeUnusualDrain, Data: map[string]any{"drop_percent": 6, "hours": 5.0, "battery_level": 74, "sentry_mode": true}}, "", "en")
	if m.Body != "Lost 6% in 5 hours while parked (now 74%). Sentry Mode is on." {
		t.Errorf("%+v", m)
	}
	if m := Render(Event{Type: "brand_new_type"}, "", "xx"); m.Title != "Tesymate" {
		t.Errorf("%+v", m)
	}
}

func TestRenderNewTypes(t *testing.T) {
	for _, tc := range []struct {
		ev   Event
		lang string
		want string
	}{
		{Event{Type: TypeDoorOpen, Data: map[string]any{"minutes": 12, "parts": []string{"trunk", "frunk"}}}, "en", "Open for 12 minutes while parked: the trunk, the frunk."},
		{Event{Type: TypeBatteryLow, Data: map[string]any{"battery_level": 18, "rated_range_km": 52.4}}, "tr", "Park halindeyken batarya %18 (52 km)."},
		{Event{Type: TypeBatteryLow, Data: map[string]any{"battery_level": 18}}, "en", "The battery is at 18% while parked."},
		{Event{Type: TypeSuperchargerIdle, Data: map[string]any{"minutes": 6, "geofence": "Supercharger Ankara"}}, "en", "Charging ended 6 minutes ago and the car is still plugged in at Supercharger Ankara. Idle fees may apply."},
		{Event{Type: TypeMQTTLost, Data: map[string]any{"minutes": 15}}, "tr", "15 dakikadır MQTT sunucusuna bağlanılamıyor: canlı veriler ve uyarılar duraklatıldı."},
	} {
		if got := Render(tc.ev, "", tc.lang).Body; got != tc.want {
			t.Errorf("%s/%s: %q", tc.ev.Type, tc.lang, got)
		}
	}
	for _, e := range Catalog {
		for _, lang := range Languages {
			if TypeLabel(e.Type, lang) == e.Type {
				t.Errorf("%s has no %s text", e.Type, lang)
			}
		}
	}
}

func TestRenderChargeAndParkedEvents(t *testing.T) {
	for _, tc := range []struct {
		ev   Event
		lang string
		want string
	}{
		{Event{Type: TypeChargeAlmostDone, Data: map[string]any{"minutes": 14, "charge_limit_soc": 80, "battery_level": 76}}, "en", "About 14 minutes left to 80% (now 76%)."},
		{Event{Type: TypeChargeAlmostDone, Data: map[string]any{"minutes": 14, "charge_limit_soc": 80, "battery_level": 76}}, "tr", "%80 sınırına yaklaşık 14 dakika kaldı (şu an %76)."},
		{Event{Type: TypeChargeStarted, Data: map[string]any{"battery_level": 40, "charge_limit_soc": 80}}, "tr", "Şarj %40 seviyesinde başladı. Sınır: %80."},
		{Event{Type: TypeSentryChanged, Data: map[string]any{"on": false}}, "tr", "Nöbetçi Modu kapatıldı."},
		{Event{Type: TypeCabinHot, Data: map[string]any{"inside_temp_c": 47.5}}, "en", "The cabin is at 47.5 °C while parked."},
		{Event{Type: TypeGeofenceLeft, Data: map[string]any{"geofence": "Ev"}}, "tr", "Ev konumundan ayrıldı."},
	} {
		if got := Render(tc.ev, "", tc.lang).Body; got != tc.want {
			t.Errorf("%s/%s: %q", tc.ev.Type, tc.lang, got)
		}
	}
}

func TestRenderMilestoneAndSummaryEvents(t *testing.T) {
	for _, tc := range []struct {
		ev   Event
		lang string
		want string
	}{
		{Event{Type: TypeOdometerMilestone, Data: map[string]any{"km": 120000}}, "tr", "Araç 120.000 km'yi geçti."},
		{Event{Type: TypeDriveSummary, Data: map[string]any{"distance_km": 35.5, "minutes": 41, "battery_used_percent": 6}}, "en", "35.5 km in 41 minutes; battery down 6%."},
		{Event{Type: TypeDriveSummary, Data: map[string]any{"distance_km": 35.5, "minutes": 41, "battery_used_percent": 6}}, "tr", "41 dakikada 35.5 km, batarya %6 azaldı."},
		{Event{Type: TypeDriveSummary, Data: map[string]any{"distance_km": 35.5, "minutes": 41, "avg_speed_kmh": 52, "energy_used_kwh": 5.2, "battery_used_percent": 6}}, "en", "35.5 km in 41 minutes; avg 52 km/h; 5.2 kWh used; battery down 6%."},
		{Event{Type: TypeDriveSummary, Data: map[string]any{"distance_km": 35.5, "minutes": 41, "avg_speed_kmh": 52, "energy_used_kwh": 5.2, "battery_used_percent": 6}}, "tr", "41 dakikada 35.5 km, ortalama 52 km/h, 5.2 kWh harcandı, batarya %6 azaldı."},
		{Event{Type: TypePhonePaired, Data: map[string]any{"name": ""}}, "tr", "Bir telefon artık bu sunucudan bildirim alıyor."},
		{Event{Type: TypeServerUpdated, Data: map[string]any{"from": "v0.1.0", "to": "v0.2.0"}}, "en", "The server now runs v0.2.0 (was v0.1.0)."},
	} {
		if got := Render(tc.ev, "", tc.lang).Body; got != tc.want {
			t.Errorf("%s/%s: %q", tc.ev.Type, tc.lang, got)
		}
	}
}

// The owner's TeslaMate pressure unit applies to every pressure in a message.
func TestRenderPressureUnit(t *testing.T) {
	tire := Event{Type: TypeTirePressureLow, Data: map[string]any{"wheels": []string{"rr"}, "pressure_bar": map[string]any{"rr": 2.31}}}
	if m := RenderUnits(tire, "", "en", Units{Pressure: "psi"}); m.Body != "Check the tire pressure: rear right 34 psi." {
		t.Errorf("psi: %+v", m)
	}
	for _, u := range []Units{{}, {Pressure: "bar"}, {Pressure: "kPa"}} {
		if m := RenderUnits(tire, "", "en", u); m.Body != "Check the tire pressure: rear right 2.3 bar." {
			t.Errorf("%+v: %+v", u, m)
		}
	}
	daily := Event{Type: TypeDailySummary, Data: map[string]any{"battery_level": 80, "tires_low": []string{"fl"}, "pressure_bar": map[string]any{"fl": 2.0}}}
	if m := RenderUnits(daily, "", "en", Units{Pressure: "psi"}); !strings.Contains(m.Body, "front left 29 psi") || strings.Contains(m.Body, "bar") {
		t.Errorf("daily psi: %q", m.Body)
	}
}

// Distances and temperatures follow the owner's TeslaMate units; the default stays km/°C.
func TestRenderLengthAndTemperatureUnits(t *testing.T) {
	imperial := Units{Length: "mi", Temperature: "F"}
	cases := []struct {
		ev           Event
		metric, impl string
	}{
		{Event{Type: TypeDriveSummary, Data: map[string]any{"distance_km": 16.1, "minutes": 20}}, "16.1 km in 20 minutes.", "10 mi in 20 minutes."},
		{Event{Type: TypeDriveSummary, Data: map[string]any{"distance_km": 16.1, "minutes": 20, "avg_speed_kmh": 48}}, "16.1 km in 20 minutes; avg 48 km/h.", "10 mi in 20 minutes; avg 30 mph."},
		{Event{Type: TypeOdometerMilestone, Data: map[string]any{"km": 16093}}, "The car passed 16,093 km.", "The car passed 10,000 mi."},
		{Event{Type: TypeWeeklySummary, Data: map[string]any{"drives": 3, "distance_km": 1609.0, "charges": 1, "energy_added_kwh": 20.0, "wh_per_km": 150.0}}, "🚗 3 drives · 1,609 km\n⚡ 150 Wh/km\n🔌 1 charge · +20 kWh", "🚗 3 drives · 1,000 mi\n⚡ 241 Wh/mi\n🔌 1 charge · +20 kWh"},
		{Event{Type: TypeBatteryLow, Data: map[string]any{"battery_level": 15, "rated_range_km": 48.3}}, "The battery is at 15% (48 km) while parked.", "The battery is at 15% (30 mi) while parked."},
		{Event{Type: TypeCabinHot, Data: map[string]any{"inside_temp_c": 45.5}}, "The cabin is at 45.5 °C while parked.", "The cabin is at 114 °F while parked."},
	}
	for _, c := range cases {
		if m := RenderUnits(c.ev, "", "en", Units{}); m.Body != c.metric {
			t.Errorf("%s metric: %q", c.ev.Type, m.Body)
		}
		if m := RenderUnits(c.ev, "", "en", imperial); m.Body != c.impl {
			t.Errorf("%s imperial: %q", c.ev.Type, m.Body)
		}
	}
	daily := Event{Type: TypeDailySummary, Data: map[string]any{"battery_level": 80, "range_km": 321.0, "outside_temp_c": 10.0, "inside_temp_c": 20.0}}
	if m := RenderUnits(daily, "", "en", Units{}); !strings.Contains(m.Body, "~321 km") || !strings.Contains(m.Body, "outside 10 °C · inside 20 °C") {
		t.Errorf("daily metric: %q", m.Body)
	}
	if m := RenderUnits(daily, "", "en", imperial); !strings.Contains(m.Body, "~199 mi") || !strings.Contains(m.Body, "outside 50 °F · inside 68 °F") || strings.Contains(m.Body, "km") || strings.Contains(m.Body, "°C") {
		t.Errorf("daily imperial: %q", m.Body)
	}
	// Every language writes the unit the owner picked.
	for _, lang := range Languages {
		m := RenderUnits(Event{Type: TypeOdometerMilestone, Data: map[string]any{"km": 16093}}, "", lang, imperial)
		if !strings.Contains(m.Body, " mi") || strings.Contains(m.Body, "km") {
			t.Errorf("%s: %q", lang, m.Body)
		}
	}
}

// The weekly summary as icon lines; the charge line is always there.
func TestRenderWeekly(t *testing.T) {
	full := map[string]any{
		"drives": 12, "distance_km": 1432.0, "duration_minutes": 1120, "energy_used_kwh": 230.4, "wh_per_km": 161.0,
		"charges": 3, "energy_added_kwh": 70.2, "charging_efficiency_percent": 92.0,
	}
	for _, tc := range []struct {
		data map[string]any
		lang string
		want string
	}{
		{full, "en", "🚗 12 drives · 1,432 km · ⏱ 18:40\n⚡ 230.4 kWh used · 161 Wh/km\n🔌 3 charges · +70.2 kWh · 📊 efficiency 92%"},
		{full, "tr", "🚗 12 sürüş · 1.432 km · ⏱ 18:40\n⚡ 230.4 kWh harcandı · 161 Wh/km\n🔌 3 şarj · +70.2 kWh · 📊 verim %92"},
		// Drives but no charges: the charge line still says 0.
		{map[string]any{"drives": 1, "distance_km": 50.0, "charges": 0, "energy_added_kwh": 0.0}, "en", "🚗 1 drive · 50 km\n🔌 0 charges · +0 kWh"},
		{map[string]any{"drives": 1, "distance_km": 50.0, "charges": 0, "energy_added_kwh": 0.0}, "tr", "🚗 1 sürüş · 50 km\n🔌 0 şarj · +0 kWh"},
		// One charge with an efficiency.
		{map[string]any{"drives": 0, "distance_km": 0.0, "charges": 1, "energy_added_kwh": 30.0, "charging_efficiency_percent": 90.0}, "en", "🔌 1 charge · +30 kWh · 📊 efficiency 90%"},
		{map[string]any{"drives": 0, "distance_km": 0.0, "charges": 0, "energy_added_kwh": 0.0}, "tr", "Bu hafta sürüş ya da şarj yok."},
	} {
		if got := Render(Event{Type: TypeWeeklySummary, Data: tc.data}, "", tc.lang).Body; got != tc.want {
			t.Errorf("%s %v:\n%s", tc.lang, tc.data, got)
		}
	}
	for _, lang := range Languages {
		body := Render(Event{Type: TypeWeeklySummary, Data: full}, "", lang).Body
		if strings.Contains(body, "%!") || strings.Count(body, "\n") != 2 {
			t.Errorf("%s: %q", lang, body)
		}
	}
}
