package store

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func at(h float64) time.Time { return t0.Add(time.Duration(h * float64(time.Hour))) }

func TestAddAwake(t *testing.T) {
	periods := []parkedPeriod{{start: at(0), end: at(10)}, {start: at(20), end: at(30)}}
	online := []interval{
		{at(-2), at(1)},  // 1 h inside the first period
		{at(5), at(6)},   // 1 h
		{at(9), at(21)},  // 1 h in the first, 1 h in the second
		{at(29), at(40)}, // 1 h
	}
	addAwake(periods, online)
	if periods[0].awakeHours != 3 || periods[1].awakeHours != 2 {
		t.Fatalf("awake = %v, %v; want 3, 2", periods[0].awakeHours, periods[1].awakeHours)
	}
}

func TestParkedDrainFit(t *testing.T) {
	// Exactly 2 km per awake hour and 0.1 km per asleep hour.
	var periods []parkedPeriod
	start := 0.0
	for i, awake := range []float64{1, 4, 0.5, 10, 2, 7} {
		hours := 12.0 + float64(i)*3
		periods = append(periods, parkedPeriod{
			driveID: int64(i), start: at(start), end: at(start + hours),
			awakeHours: awake, lostKm: 2*awake + 0.1*(hours-awake),
		})
		start += hours + 1
	}
	eff := 0.15
	d := parkedDrain(periods, &eff, time.UTC)
	if d.KmPerAwakeHour == nil || *d.KmPerAwakeHour != 2 || *d.KmPerAsleepHour != 0.1 {
		t.Fatalf("fit = %v / %v; want 2 / 0.1", d.KmPerAwakeHour, d.KmPerAsleepHour)
	}
	if d.Periods != 6 || len(d.Monthly) != 1 || len(d.Worst) != 5 {
		t.Fatalf("periods %d, months %d, worst %d", d.Periods, len(d.Monthly), len(d.Worst))
	}
	// Worst first: the 10-awake-hour period has the highest loss per day.
	if d.Worst[0].DriveId != 3 {
		t.Fatalf("worst[0] = drive %d, want 3", d.Worst[0].DriveId)
	}
	if d.KwhPerDay == nil || d.EnergyLostKwh == nil {
		t.Fatal("energy missing with a known efficiency")
	}
}

func TestParkedDrainNoFitWithoutAsleepTime(t *testing.T) {
	// Awake the whole time: awake and asleep cannot be told apart.
	p := []parkedPeriod{{start: at(0), end: at(48), awakeHours: 48, lostKm: 50}}
	d := parkedDrain(p, nil, time.UTC)
	if d.KmPerAwakeHour != nil || d.KwhPerDay != nil {
		t.Fatalf("fit or energy without data: %v %v", d.KmPerAwakeHour, d.KwhPerDay)
	}
	if *d.KmPerDay != 25 || *d.AwakePercent != 100 {
		t.Fatalf("km/day %v awake %v", *d.KmPerDay, *d.AwakePercent)
	}
}

func TestParkedDrainPlaces(t *testing.T) {
	name := func(s string) *string { return &s }
	var periods []parkedPeriod
	start := 0.0
	for i, place := range []*string{name("A"), name("B"), name("C"), name("D"), name("E"), name("F"), nil, name("A")} {
		periods = append(periods, parkedPeriod{driveID: int64(i), start: at(start), end: at(start + 2), place: place, lostKm: 1})
		start += 3
	}
	d := parkedDrain(periods, nil, time.UTC)
	// A (two periods) first, then four more places, then "other" = F + unknown.
	if len(d.ByPlace) != 6 || *d.ByPlace[0].Key != "A" || d.ByPlace[0].Periods != 2 {
		t.Fatalf("by place = %+v", d.ByPlace)
	}
	if last := d.ByPlace[5]; last.Key != nil || last.Periods != 2 {
		t.Fatalf("other = %+v", last)
	}
}
