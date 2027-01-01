package store

import (
	"context"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
)

func TestDriveAnalyticsTagsAndCost(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	work := mustTag(t, s, 1, "Work")
	d1 := addDrive(t, db, 1, day, nil, 20)               // tagged Work
	addDrive(t, db, 1, day.Add(24*time.Hour), nil, 40)   // untagged
	addDrive(t, db, 2, day, nil, 99)                     // other car
	addDrive(t, db, 1, day.AddDate(-1, 0, 0), nil, 1000) // before the range
	if _, err := s.SetItemTags(ctx, 1, "drive", d1, []int32{work.Id}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	q := AnalyticsQuery{From: &from, To: &to, Loc: time.UTC, Bucket: BucketWeek, WeekStart: time.Monday}

	// No charge with a cost anywhere: no price, no cost.
	out, err := s.DriveAnalytics(ctx, 1, q, now)
	if err != nil {
		t.Fatal(err)
	}
	if out.Totals.Drives != 2 || out.Totals.DistanceKm != 60 || out.Totals.Cost != nil || out.CostBasis.PricePerKwh != nil {
		t.Fatalf("all drives: %+v %+v", out.Totals, out.CostBasis)
	}
	if len(out.Buckets) != 5 || out.Buckets[0].Date.Format(time.DateOnly) != "2026-06-29" {
		t.Fatalf("weeks = %d, first %s", len(out.Buckets), out.Buckets[0].Date.Format(time.DateOnly))
	}

	// A costed charge before the range only: the price falls back to all time.
	addCharge(t, db, 1, day.AddDate(0, -2, 0), nil, 50, 100)
	out, _ = s.DriveAnalytics(ctx, 1, q, now)
	if out.CostBasis.Source == nil || *out.CostBasis.Source != api.AllTime || *out.CostBasis.PricePerKwh != 2 {
		t.Fatalf("all-time basis: %+v", out.CostBasis)
	}
	// One in the range wins: 30 for 10 kWh is 3 per kWh. 60 km × 0.15 kWh/km = 9 kWh → 27.
	addCharge(t, db, 1, day, nil, 10, 30)
	out, _ = s.DriveAnalytics(ctx, 1, q, now)
	if *out.CostBasis.Source != api.Range || *out.CostBasis.PricePerKwh != 3 || *out.Totals.Cost != 27 {
		t.Fatalf("range basis: %+v cost %v", out.CostBasis, out.Totals.Cost)
	}

	q.Tags = TagFilter{TagIDs: []int32{work.Id}}
	out, _ = s.DriveAnalytics(ctx, 1, q, now)
	if out.Totals.Drives != 1 || out.Totals.DistanceKm != 20 {
		t.Fatalf("work only: %+v", out.Totals)
	}
	q.Tags = TagFilter{Untagged: true}
	out, _ = s.DriveAnalytics(ctx, 1, q, now)
	if out.Totals.Drives != 1 || out.Totals.DistanceKm != 40 {
		t.Fatalf("untagged only: %+v", out.Totals)
	}
}

func TestDriveMap(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	withPath := addDrive(t, db, 1, day, nil, 5)
	addDrive(t, db, 1, day.Add(time.Hour), nil, 3) // no positions
	for i := range 20 {
		if _, err := db.Exec(ctx, `INSERT INTO public.positions (date, drive_id, latitude, longitude) VALUES ($1, $2, $3, 29.0)`,
			day.Add(time.Duration(i)*time.Minute), withPath, 41.0+float64(i)*0.001); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := OpenRange(nil, nil)
	m, err := s.DriveMap(ctx, 1, all, 10, TagFilter{}, PlaceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Drives) != 2 || m.Truncated || m.Pending != nil {
		t.Fatalf("map: %d drives, truncated %v, pending %v", len(m.Drives), m.Truncated, m.Pending)
	}
	// Newest first: the drive without positions has an empty route; the straight line keeps its ends.
	if m.Drives[0].Polyline != "" || m.Drives[1].Polyline != encodePolyline([]latLng{{41.0, 29.0}, {41.019, 29.0}}) {
		t.Fatalf("polylines %q %q", m.Drives[0].Polyline, m.Drives[1].Polyline)
	}
	var cached int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM tesymate.drive_route`).Scan(&cached); err != nil || cached != 2 {
		t.Fatalf("cached %d routes, err %v", cached, err)
	}
	m, _ = s.DriveMap(ctx, 1, all, 1, TagFilter{}, PlaceFilter{})
	if len(m.Drives) != 1 || !m.Truncated {
		t.Fatalf("limit: %d drives, truncated %v", len(m.Drives), m.Truncated)
	}
}
