package store

import (
	"context"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
)

func TestAggregateParked(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC)
	at := func(m, d, h int) time.Time { return time.Date(2026, time.Month(m), d, h, 0, 0, 0, time.UTC) }
	spots := []parkedSpot{
		{start: at(1, 2, 18), end: at(1, 3, 8), lostKm: f(4)},    // 14 h overnight
		{start: at(1, 3, 9), end: at(1, 3, 17), charged: true},   // charged: no loss measured
		{start: at(1, 31, 20), end: at(2, 2, 8), lostKm: f(6)},   // counts in January, where it began
		{start: at(2, 5, 12), end: at(2, 5, 13), lostKm: f(0.4)}, // short stop in February
	}
	price := 2.0
	q := AnalyticsQuery{From: &from, Loc: time.UTC, Bucket: BucketMonth}
	out, err := aggregateParked(spots, f(0.15), q, api.DriveCostBasis{PricePerKwh: &price, CostedCharges: 1}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(out.Buckets))
	}
	jan, feb := out.Buckets[0], out.Buckets[1]
	if jan.Parks != 3 || jan.MeasuredParks != 2 || jan.DurationMin != (14+8+36)*60 || *jan.RangeLostKm != 10 {
		t.Errorf("january = %+v", jan)
	}
	if *jan.EnergyLostKwh != 1.5 || *jan.Cost != 3 { // 10 km × 0.15 kWh/km × 2
		t.Errorf("january energy %v cost %v", *jan.EnergyLostKwh, *jan.Cost)
	}
	if feb.Parks != 1 || feb.DurationMin != 60 || *feb.RangeLostKm != 0.4 {
		t.Errorf("february = %+v", feb)
	}
	if out.Totals.Parks != 4 || out.Totals.MeasuredParks != 3 || *out.Totals.RangeLostKm != 10.4 {
		t.Errorf("totals = %+v", out.Totals)
	}

	// Only charged parks: nothing measured, so no loss and no cost.
	out, _ = aggregateParked(spots[1:2], f(0.15), q, api.DriveCostBasis{PricePerKwh: &price}, now)
	if out.Totals.RangeLostKm != nil || out.Totals.EnergyLostKwh != nil || out.Totals.Cost != nil {
		t.Errorf("charged only = %+v", out.Totals)
	}
}

func TestParkedAnalyticsAndMap(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	d1 := addDrive(t, db, 1, day, nil, 10)
	d2 := addDrive(t, db, 1, day.Add(10*time.Hour), nil, 10)
	d3 := addDrive(t, db, 1, day.Add(30*time.Hour), nil, 10)
	addDrive(t, db, 2, day.Add(time.Hour), nil, 10) // other car
	// d1 ends at 300 km and d2 starts at 295: 5 km lost. A charge between d2 and d3.
	for _, u := range []struct {
		id     int64
		s0, s1 float64
	}{{d1, 310, 300}, {d2, 295, 285}, {d3, 330, 320}} {
		if _, err := db.Exec(ctx, `UPDATE public.drives SET start_rated_range_km = $2, end_rated_range_km = $3 WHERE id = $1`, u.id, u.s0, u.s1); err != nil {
			t.Fatal(err)
		}
	}
	addCharge(t, db, 1, day.Add(20*time.Hour), nil, 10, 30) // 3 per kWh
	from := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

	out, err := s.ParkedAnalytics(ctx, 1, AnalyticsQuery{From: &from, To: &to, Loc: time.UTC, Bucket: BucketMonth}, now)
	if err != nil {
		t.Fatal(err)
	}
	tot := out.Totals
	// 5 km × 0.15 kWh/km = 0.75 kWh, × 3 = 2.25.
	if tot.Parks != 3 || tot.MeasuredParks != 1 || *tot.RangeLostKm != 5 || *tot.EnergyLostKwh != 0.75 || *tot.Cost != 2.25 {
		t.Fatalf("totals = %+v", tot)
	}

	m, err := s.ParkedMap(ctx, 1, Range{From: from, To: to}, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Parks) != 2 || !m.Truncated {
		t.Fatalf("map = %+v", m)
	}
	// Newest first: d3's park is still going, d2's had a charge.
	if m.Parks[0].DriveId != d3 || m.Parks[0].EndDate != nil || m.Parks[1].DriveId != d2 || !m.Parks[1].Charged || m.Parks[1].RangeLostKm != nil {
		t.Fatalf("map parks = %+v", m.Parks)
	}
	if m.Parks[1].DurationMin != 20*60-30 {
		t.Fatalf("d2 park minutes = %d", m.Parks[1].DurationMin)
	}
}
