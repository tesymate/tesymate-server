package store

import (
	"testing"
	"time"
)

func TestChargingStats(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	lvl := func(v int16) *int16 { return &v }
	dur := func(v int32) *int32 { return &v }
	home, sc := "HOME", "Supercharger"
	ist, _ := time.LoadLocation("Europe/Istanbul")
	sessions := []chargeSession{
		// 31 Oct 22:30 UTC is 1 Nov in Istanbul.
		{start: time.Date(2026, 10, 31, 22, 30, 0, 0, time.UTC), added: f(30), used: f(32), cost: f(90),
			durationMin: dur(180), startLevel: lvl(30), endLevel: lvl(80), place: &home},
		{start: time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC), added: f(20), used: f(21), cost: f(70),
			durationMin: dur(120), startLevel: lvl(40), endLevel: lvl(80), place: &home},
		// DC without a cost: must not dilute the cost per kWh.
		{start: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC), added: f(40), used: f(42),
			durationMin: dur(30), startLevel: lvl(20), endLevel: lvl(80), place: &sc, fast: true},
	}
	s := chargingStats(sessions, ist)

	if s.All.Sessions != 3 || s.All.EnergyAddedKwh != 90 {
		t.Fatalf("all = %+v", s.All)
	}
	if s.Ac.Sessions != 2 || *s.Ac.CostPerKwh != 3.2 || s.Ac.CostedSessions != 2 {
		t.Fatalf("ac = %+v", s.Ac)
	}
	if s.Dc.Cost != nil || s.Dc.CostPerKwh != nil || *s.Dc.AvgPowerKw != 80 {
		t.Fatalf("dc = %+v", s.Dc)
	}
	if *s.All.CostPerKwh != 3.2 { // 160 / 50 kWh with a cost, not 160 / 90
		t.Fatalf("all cost per kWh = %v", *s.All.CostPerKwh)
	}
	if *s.Ac.EnergySharePercent != 55.6 || *s.Ac.AvgStartLevel != 35 {
		t.Fatalf("ac share/start = %v / %v", *s.Ac.EnergySharePercent, *s.Ac.AvgStartLevel)
	}
	if len(s.Monthly) != 1 || s.Monthly[0].Month != "2026-11" || s.Monthly[0].AcKwh != 50 || s.Monthly[0].DcKwh != 40 {
		t.Fatalf("monthly = %+v", s.Monthly)
	}
	if len(s.ByPlace) != 2 || *s.ByPlace[0].Key != "HOME" || s.ByPlace[1].DcSessions != 1 {
		t.Fatalf("by place = %+v", s.ByPlace)
	}
}
