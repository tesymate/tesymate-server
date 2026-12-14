package store

import (
	"math"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/tesymate/tesymate-server/internal/api"
)

func TestYearReview(t *testing.T) {
	day := func(m time.Month, d int, km float64, drives int, cost *float64) api.StatsDay {
		used := km * 0.15
		return api.StatsDay{
			Date: openapi_types.Date{Time: time.Date(2026, m, d, 0, 0, 0, 0, time.UTC)}, DistanceKm: km,
			Drives: drives, DurationMin: drives * 20, EnergyUsedKwh: &used, Cost: cost,
		}
	}
	c := 50.0
	y := yearReview(2026, []api.StatsDay{
		day(time.January, 3, 40, 2, nil),
		day(time.March, 10, 300, 1, &c),
		day(time.March, 11, 0, 0, nil),
		day(time.July, 1, 120, 3, nil),
	})
	if y.Drives != 6 || y.DistanceKm != 460 || y.DaysDriven != 3 || y.DrivingMinutes != 120 {
		t.Fatalf("totals = %+v", y)
	}
	if *y.BusiestMonth != 3 || y.MonthlyKm[2] != 300 || y.MonthlyKm[6] != 120 {
		t.Fatalf("months = %v busiest %v", y.MonthlyKm, *y.BusiestMonth)
	}
	if y.BusiestDay.DistanceKm != 300 || y.BusiestDay.Date.Time.Day() != 10 {
		t.Fatalf("busiest day = %+v", y.BusiestDay)
	}
	if *y.WhPerKm != 150 || *y.Cost != 50 {
		t.Fatalf("wh/km %v cost %v", *y.WhPerKm, *y.Cost)
	}
	daily := *y.DailyKm
	if len(daily) != 365 || daily[2] != 40 || daily[68] != 300 || daily[69] != 0 {
		t.Fatalf("daily = len %d, %v %v", len(daily), daily[2], daily[68])
	}
	mw := *y.MonthlyWhPerKm
	if mw[0] == nil || *mw[0] != 150 || mw[1] != nil {
		t.Fatalf("monthly wh/km = %v", mw)
	}
	if l := len(*yearReview(2024, nil).DailyKm); l != 366 {
		t.Fatalf("leap year days = %d", l)
	}
	if e := yearReview(2026, nil); e.BusiestMonth != nil || e.BusiestDay != nil || len(e.MonthlyKm) != 12 {
		t.Fatalf("empty year = %+v", e)
	}
}

func TestMonthlyParked(t *testing.T) {
	k := func(s string) *string { return &s }
	got := monthlyParked(2026, []api.ParkedDrainGroup{
		{Key: k("2026-01"), RangeLostKm: 12.34},
		{Key: k("2026-12"), RangeLostKm: 5},
		{Key: k("2025-12"), RangeLostKm: 99},
		{Key: nil, RangeLostKm: 7},
	})
	if len(got) != 12 || got[0] != 12.3 || got[11] != 5 || got[5] != 0 {
		t.Fatalf("monthly parked = %v", got)
	}
}

func TestCircularMinute(t *testing.T) {
	at := func(mins ...float64) *int {
		var s, c float64
		for _, m := range mins {
			a := m / 1440 * 2 * math.Pi
			s += math.Sin(a)
			c += math.Cos(a)
		}
		n := float64(len(mins))
		return circularMinute(s/n, c/n)
	}
	if m := at(23*60+30, 30); m == nil || (*m != 0 && *m != 1439) {
		t.Fatalf("around midnight = %v", m)
	}
	if m := at(13*60, 14*60); m == nil || *m != 13*60+30 {
		t.Fatalf("afternoon = %v", *m)
	}
	if m := at(0, 720); m != nil {
		t.Fatalf("opposite times = %v, want nil", *m)
	}
}
