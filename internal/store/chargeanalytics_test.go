package store

import (
	"context"
	"testing"
	"time"
)

func TestAggregateCharges(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 2, 20, 0, 0, 0, 0, time.UTC)
	charges := []analyticsCharge{
		{Start: time.Date(2026, 1, 3, 20, 0, 0, 0, time.UTC), Added: 20, Used: f(22), RangeKm: 130, Min: 300, Cost: f(40)},
		{Start: time.Date(2026, 1, 9, 12, 0, 0, 0, time.UTC), DC: true, Added: 40, Used: f(41), RangeKm: 260, Min: 30},
		// Free charge: counts in cost (it lowers the price). Used below added: capped at 100 %.
		{Start: time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC), Added: 10, Used: f(9.5), RangeKm: 65, Min: 120, Cost: f(0)},
	}
	q := AnalyticsQuery{From: &from, Loc: time.UTC, Bucket: BucketMonth}
	out, err := aggregateCharges(charges, q, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(out.Buckets))
	}
	jan, feb := out.Buckets[0], out.Buckets[1]
	if jan.Charges != 2 || jan.DcCharges != 1 || jan.EnergyAddedKwh != 60 || jan.DcEnergyAddedKwh != 40 ||
		jan.RangeAddedKm != 390 || jan.DurationMin != 330 || *jan.EnergyUsedKwh != 63 {
		t.Errorf("january = %+v", jan)
	}
	// Only the first charge has a cost: 40 for 20 kWh.
	if *jan.Cost != 40 || *jan.CostPerKwh != 2 || jan.CostedCharges != 1 {
		t.Errorf("january cost = %v %v %d", *jan.Cost, *jan.CostPerKwh, jan.CostedCharges)
	}
	if *jan.Efficiency != 0.9524 { // 60 / 63
		t.Errorf("january efficiency = %v", *jan.Efficiency)
	}
	if *feb.Efficiency != 1 || *feb.Cost != 0 || *feb.CostPerKwh != 0 {
		t.Errorf("february = %+v", feb)
	}
	tot := out.Totals
	if tot.Charges != 3 || tot.EnergyAddedKwh != 70 || *tot.Cost != 40 || *tot.CostPerKwh != 1.3333 || tot.CostedCharges != 2 {
		t.Errorf("totals = %+v", tot)
	}

	// Nothing measured: energy used, efficiency and cost stay null.
	out, _ = aggregateCharges([]analyticsCharge{{Start: from, Added: 5}}, q, now)
	if out.Totals.EnergyUsedKwh != nil || out.Totals.Efficiency != nil || out.Totals.Cost != nil {
		t.Errorf("unmeasured totals = %+v", out.Totals)
	}
}

func TestChargeAnalyticsAndMap(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	work := mustTag(t, s, 1, "Work")
	c1 := addCharge(t, db, 1, day, nil, 20, 40)
	c2 := addCharge(t, db, 1, day.Add(24*time.Hour), nil, 30, 0)
	addCharge(t, db, 2, day, nil, 99, 1) // other car
	if _, err := db.Exec(ctx, `INSERT INTO public.charges (charging_process_id, date, fast_charger_present, battery_level, charge_energy_added, charger_power)
		VALUES ($1, $2, true, 50, 10, 120)`, c2, day.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetItemTags(ctx, 1, "charge", c1, []int32{work.Id}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	q := AnalyticsQuery{From: &from, To: &to, Loc: time.UTC, Bucket: BucketMonth}

	out, err := s.ChargeAnalytics(ctx, 1, q, now)
	if err != nil {
		t.Fatal(err)
	}
	if out.Totals.Charges != 2 || out.Totals.DcCharges != 1 || out.Totals.EnergyAddedKwh != 50 || *out.Totals.Cost != 40 {
		t.Fatalf("all: %+v", out.Totals)
	}
	q.Charger = ChargerDC
	out, _ = s.ChargeAnalytics(ctx, 1, q, now)
	if out.Totals.Charges != 1 || out.Totals.EnergyAddedKwh != 30 {
		t.Fatalf("dc only: %+v", out.Totals)
	}
	q.Charger = ""
	q.Tags = TagFilter{TagIDs: []int32{work.Id}}
	out, _ = s.ChargeAnalytics(ctx, 1, q, now)
	if out.Totals.Charges != 1 || out.Totals.EnergyAddedKwh != 20 {
		t.Fatalf("work only: %+v", out.Totals)
	}

	m, err := s.ChargeMap(ctx, 1, Range{From: from, To: to}, 1, "", TagFilter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Charges) != 1 || !m.Truncated || m.Charges[0].Id != c2 || !m.Charges[0].Dc {
		t.Fatalf("map limit 1: %+v", m)
	}
	m, _ = s.ChargeMap(ctx, 1, Range{From: from, To: to}, 10, ChargerAC, TagFilter{}, nil)
	if len(m.Charges) != 1 || m.Charges[0].Id != c1 || m.Charges[0].Dc || m.Truncated {
		t.Fatalf("map ac: %+v", m)
	}
}
