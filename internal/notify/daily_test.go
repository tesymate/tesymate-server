package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDailySummaryOncePerDay(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	settings := Settings{Language: "en", Timezone: "Europe/Istanbul", Params: Params{"daily_summary_time": 8 * 60}}
	settings.SetEnabled(TypeDailySummary, true)
	_ = st.SaveSettings(ctx, settings)
	snap := map[string]any{"battery_level": 36, "plugged_in": false}
	at := time.Date(2026, 11, 28, 5, 5, 0, 0, time.UTC) // 08:05 in Istanbul
	e.dailySummary(ctx, 1, snap, at.Add(-10*time.Minute), settings)
	e.dailySummary(ctx, 1, snap, at, settings)
	e.dailySummary(ctx, 1, snap, at.Add(time.Hour), settings)
	e.dailySummary(ctx, 1, map[string]any{}, at.Add(24*time.Hour), settings) // no battery yet: wait
	e.dailySummary(ctx, 1, snap, at.Add(24*time.Hour+time.Minute), settings)
	if got := rec.got(); len(got) != 2 || got[0] != TypeDailySummary || got[1] != TypeDailySummary {
		t.Fatalf("%v", got)
	}
	off := settings
	off.SetEnabled(TypeDailySummary, false)
	e.dailySummary(ctx, 2, snap, at, off)
	if len(rec.got()) != 2 {
		t.Error("sent while off")
	}
}

// Moving the time later on a day whose summary went out sends one at the new time.
func TestDailySummaryTimeMovedLater(t *testing.T) {
	e, st, rec := newTestEngine(t)
	ctx := context.Background()
	settings := Settings{Language: "en", Timezone: "Europe/Istanbul", Params: Params{"daily_summary_time": 8 * 60}}
	settings.SetEnabled(TypeDailySummary, true)
	_ = st.SaveSettings(ctx, settings)
	snap := map[string]any{"battery_level": 36}
	day := time.Date(2026, 12, 4, 5, 5, 0, 0, time.UTC) // 08:05 in Istanbul
	e.dailySummary(ctx, 1, snap, day, settings)

	later := settings
	later.Params = Params{"daily_summary_time": 21*60 + 55}
	_ = st.SaveSettings(ctx, later)
	e.dailySummary(ctx, 1, snap, day.Add(13*time.Hour+40*time.Minute), later) // 21:45: not yet
	e.dailySummary(ctx, 1, snap, day.Add(13*time.Hour+50*time.Minute), later) // 21:55
	e.dailySummary(ctx, 1, snap, day.Add(14*time.Hour), later)                // 22:05: already sent
	if got := rec.got(); len(got) != 2 {
		t.Fatalf("want the 08:00 and the 21:55 summary, got %v", got)
	}
}

func TestDailySummaryText(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 28, 8, 5, 0, 0, loc)
	parked := now.Add(-14 * time.Hour)
	tempsAt := now.Add(-6 * time.Hour)
	in, out := 9.4, 3.6
	snap := map[string]any{
		"battery_level": 36, "rated_range_km": 154.2, "charge_limit_soc": 80, "plugged_in": false,
		"locked": true, "state": "asleep", "doors_open": false, "trunk_open": true,
		"tpms_soft_warning": map[string]any{"rr": true}, "tpms_bar": map[string]any{"rr": 2.41},
	}
	cs := CarStatus{Place: "Home", ParkedSince: &parked, TempsAt: &tempsAt, InsideC: &in, OutsideC: &out}
	d := dailyData(snap, cs, 36, now, loc, Params{})
	d["drain_percent"], d["drain_hours"] = 1, 14.0

	got := Render(Event{Type: TypeDailySummary, Data: d}, "STESLA", "tr")
	lines := strings.Split(got.Body, "\n")
	expect := []string{
		"📍 Home · 🔒 kilitli",
		"🔋 %36 · ~154 km · 🔌 şarja takılı değil (sınır %80)",
		"🌡️ dış 4 °C · iç 9 °C (6 saat önce) · 🅿️ 14 saattir park halinde",
		"📉 park halinde 14 saatte %1 kayıp",
		"⚠ Açık: bagaj",
		"⚠ Lastik basıncı: sağ arka 2.4 bar",
	}
	if got.Title != "STESLA: Günlük durum" || strings.Join(lines, "\n") != strings.Join(expect, "\n") {
		t.Fatalf("%q\n%s", got.Title, got.Body)
	}

	if d["temps_at"] != "02:05" {
		t.Fatalf("temps_at for webhooks: %v", d["temps_at"])
	}

	// Temperatures from days ago say so in days.
	old := now.Add(-75 * time.Hour)
	cs.TempsAt = &old
	got = Render(Event{Type: TypeDailySummary, Data: dailyData(snap, cs, 36, now, loc, Params{})}, "", "en")
	if line := strings.Split(got.Body, "\n")[2]; line != "🌡️ outside 4 °C · inside 9 °C (3 days ago) · 🅿️ parked for 14 h" {
		t.Fatalf("%s", line)
	}

	// Charging, fresh temperatures, a geofence from MQTT, while driving nothing about parking.
	snap = map[string]any{"battery_level": 62, "charging_state": "Charging", "plugged_in": true,
		"time_to_full_charge_h": 0.5, "charge_limit_soc": 80, "geofence": "Work", "locked": false}
	fresh := now.Add(-10 * time.Minute)
	cs = CarStatus{Place: "Elsewhere", ParkedSince: &parked, TempsAt: &fresh, OutsideC: &out}
	got = Render(Event{Type: TypeDailySummary, Data: dailyData(snap, cs, 62, now, loc, Params{})}, "", "en")
	if got.Body != "📍 Work · 🔓 unlocked ⚠\n🔋 62% · ⚡ charging, done 08:35 (80%)\n🌡️ outside 4 °C" {
		t.Fatalf("%s", got.Body)
	}

	// Everything shut, Sentry Mode and climate both ways, a low battery.
	snap = map[string]any{"battery_level": 15, "plugged_in": true, "locked": true,
		"doors_open": false, "windows_open": false, "trunk_open": false,
		"sentry_mode": false, "is_climate_on": true}
	got = Render(Event{Type: TypeDailySummary, Data: dailyData(snap, CarStatus{}, 15, now, loc, Params{})}, "", "tr")
	if got.Body != "🔒 kilitli\n🪫 %15 · 🔌 şarja takılı\n🚪 kapı ve pencereler kapalı · 🛡️ Nöbetçi Modu kapalı · ❄️ klima açık" {
		t.Fatalf("%s", got.Body)
	}
	snap["sentry_mode"], snap["is_climate_on"], snap["windows_open"] = true, false, true
	got = Render(Event{Type: TypeDailySummary, Data: dailyData(snap, CarStatus{}, 15, now, loc, Params{})}, "", "en")
	if got.Body != "🔒 locked\n🪫 15% · 🔌 plugged in\n🛡️ Sentry Mode is on · ❄️ climate off\n⚠ Open: a window" {
		t.Fatalf("%s", got.Body)
	}
	// Unknown doors (no MQTT yet): no "closed" claim.
	delete(snap, "doors_open")
	snap["windows_open"] = false
	if d := dailyData(snap, CarStatus{}, 15, now, loc, Params{}); d["closed"] != nil {
		t.Fatalf("closed without doors_open: %v", d)
	}
}
