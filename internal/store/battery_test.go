package store

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestMedianAndRolling(t *testing.T) {
	if m := median([]float64{3, 1, 2}); m != 2 {
		t.Errorf("odd median = %v", m)
	}
	if m := median([]float64{4, 1, 3, 2}); m != 2.5 {
		t.Errorf("even median = %v", m)
	}
	if !math.IsNaN(median(nil)) {
		t.Error("empty median should be NaN")
	}
	// A single outlier must not move the smoothed line.
	got := rollingMedian([]float64{420, 421, 470, 422, 421}, 5)
	if slices.Max(got) > 422 {
		t.Errorf("outlier leaked into smoothed series: %v", got)
	}
}

func TestBatteryHealth(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 1, d, 12, 0, 0, 0, time.UTC) }
	ranges := []float64{430, 431, 430, 432, 431, 428, 426, 425, 424, 425}
	var samples []batterySample
	for i, r := range ranges {
		samples = append(samples, batterySample{date: day(i + 1), range100: r})
	}
	eff, added := 0.15, 1300.0
	h := batteryHealth(samples, &eff, &added)

	if h.Sessions != 10 || len(h.Points) != 10 {
		t.Fatalf("sessions %d, points %d", h.Sessions, len(h.Points))
	}
	if *h.CurrentRange100Km != 425 { // median of the last five
		t.Errorf("current range = %v", *h.CurrentRange100Km)
	}
	if *h.ReferenceRange100Km != 431 { // best rolling median
		t.Errorf("reference range = %v", *h.ReferenceRange100Km)
	}
	if d := *h.DegradationPercent; d < 1.3 || d > 1.5 { // (431-425)/431
		t.Errorf("degradation = %v", d)
	}
	if c := *h.CurrentCapacityKwh; c != 63.75 { // 425 × 0.15
		t.Errorf("capacity = %v", c)
	}
	if c := *h.Cycles; c < 20.0 || c > 20.2 { // 1300 / 64.65
		t.Errorf("cycles = %v", c)
	}
}

func TestBatteryHealthWithoutEfficiencyOrData(t *testing.T) {
	h := batteryHealth([]batterySample{{date: time.Now(), range100: 400}}, nil, nil)
	if h.CurrentCapacityKwh != nil || h.Cycles != nil || h.Points[0].CapacityKwh != nil {
		t.Error("capacity needs the car's efficiency")
	}
	if *h.CurrentRange100Km != 400 || *h.DegradationPercent != 0 {
		t.Errorf("range-only result wrong: %+v", h)
	}
	empty := batteryHealth(nil, nil, nil)
	if empty.Sessions != 0 || empty.DegradationPercent != nil || empty.Points == nil {
		t.Errorf("empty result wrong: %+v", empty)
	}
}
