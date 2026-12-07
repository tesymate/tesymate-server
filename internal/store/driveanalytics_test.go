package store

import (
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
)

func TestBucketStart(t *testing.T) {
	ist, _ := time.LoadLocation("Europe/Istanbul")
	// 2026-11-22 22:30 UTC is Monday 23 Nov 01:30 in Istanbul.
	at := time.Date(2026, 11, 22, 22, 30, 0, 0, time.UTC)
	cases := []struct {
		bucket string
		ws     time.Weekday
		want   string
	}{
		{BucketDay, time.Monday, "2026-11-23"},
		{BucketWeek, time.Monday, "2026-11-23"},
		{BucketWeek, time.Sunday, "2026-11-22"},
		{BucketWeek, time.Saturday, "2026-11-21"},
		{BucketMonth, time.Monday, "2026-11-01"},
	}
	for _, c := range cases {
		if got := bucketStart(at, ist, c.bucket, c.ws).Format(time.DateOnly); got != c.want {
			t.Errorf("%s/%v: got %s, want %s", c.bucket, c.ws, got, c.want)
		}
	}
}

func TestAggregateDrives(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	drives := []analyticsDrive{
		{Start: time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC), Km: 30, Min: 30, Kwh: f(4.5), Temp: f(3), SpeedMax: i(110)},
		{Start: time.Date(2026, 1, 20, 8, 0, 0, 0, time.UTC), Km: 10, Min: 20, Kwh: f(2), Temp: f(-2), SpeedMax: i(70)},
		// Short and without energy: counts in distance and time, not in consumption.
		{Start: time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC), Km: 0.5, Min: 3},
		{Start: time.Date(2026, 3, 3, 8, 0, 0, 0, time.UTC), Km: 260, Min: 120, Kwh: f(39), Temp: f(12), SpeedMax: i(150)},
	}
	price := 3.0
	q := AnalyticsQuery{From: &from, To: &to, Loc: time.UTC, Bucket: BucketMonth}
	out, err := aggregateDrives(drives, q, api.DriveCostBasis{PricePerKwh: &price, CostedCharges: 2}, now)
	if err != nil {
		t.Fatal(err)
	}
	// January to March: the range ends in the future, so buckets stop at now.
	if len(out.Buckets) != 3 {
		t.Fatalf("buckets = %d, want 3", len(out.Buckets))
	}
	jan, feb, mar := out.Buckets[0], out.Buckets[1], out.Buckets[2]
	if jan.Drives != 2 || jan.DistanceKm != 40 || jan.DurationMin != 50 || *jan.EnergyUsedKwh != 6.5 {
		t.Errorf("january = %+v", jan)
	}
	if *jan.WhPerKm != 163 || *jan.AvgSpeedKmh != 48 || *jan.MaxSpeedKmh != 110 || *jan.Cost != 19.5 {
		t.Errorf("january derived = wh %v speed %v max %v cost %v", *jan.WhPerKm, *jan.AvgSpeedKmh, *jan.MaxSpeedKmh, *jan.Cost)
	}
	if feb.Drives != 0 || feb.EnergyUsedKwh != nil || feb.WhPerKm != nil || feb.Cost != nil {
		t.Errorf("february should be empty: %+v", feb)
	}
	if mar.Drives != 2 || mar.DistanceKm != 260.5 || *mar.WhPerKm != 150 {
		t.Errorf("march = %+v", mar)
	}
	tot := out.Totals
	if tot.Drives != 4 || tot.DistanceKm != 300.5 || *tot.EnergyUsedKwh != 45.5 || *tot.Cost != 136.5 || *tot.MaxSpeedKmh != 150 {
		t.Errorf("totals = %+v", tot)
	}
	if *tot.CostPerKm != 0.454 {
		t.Errorf("cost per km = %v", *tot.CostPerKm)
	}
	// Temperature bands: -5..0 (one drive), 0..5 (one), 10..15 (one).
	if len(out.ByTemperature) != 3 || out.ByTemperature[0].From != -5 || *out.ByTemperature[0].To != 0 {
		t.Errorf("by temperature = %+v", out.ByTemperature)
	}
	// Speed bands by average speed: 30 km/h, 60 km/h and 130 km/h (open-ended from 120).
	last := out.BySpeed[len(out.BySpeed)-1]
	if len(out.BySpeed) != 3 || out.BySpeed[0].From != 30 || last.From != 120 || last.To != nil {
		t.Errorf("by speed = %+v", out.BySpeed)
	}
}

func TestAggregateDrivesOpenRange(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	q := AnalyticsQuery{Loc: time.UTC, Bucket: BucketDay}
	// No drives and no bounds: no buckets, no cost.
	out, err := aggregateDrives(nil, q, api.DriveCostBasis{}, now)
	if err != nil || len(out.Buckets) != 0 || out.Totals.Cost != nil {
		t.Fatalf("empty: %+v %v", out, err)
	}
	// Open start begins at the first drive.
	drives := []analyticsDrive{{Start: time.Date(2026, 1, 8, 9, 0, 0, 0, time.UTC), Km: 5, Min: 10}}
	out, _ = aggregateDrives(drives, q, api.DriveCostBasis{}, now)
	if len(out.Buckets) != 3 || out.Buckets[0].Date.Format(time.DateOnly) != "2026-01-08" {
		t.Fatalf("open start buckets = %+v", out.Buckets)
	}
	// Too many buckets is a client error.
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	q.From = &old
	if _, err := aggregateDrives(drives, q, api.DriveCostBasis{}, now); err == nil {
		t.Fatal("expected an error for more than 1000 day buckets")
	}
}

func TestEncodePolyline(t *testing.T) {
	// Google's documented example.
	got := encodePolyline([]latLng{{38.5, -120.2}, {40.7, -120.95}, {43.252, -126.453}})
	if want := "_p~iF~ps|U_ulLnnqC_mqNvxq`@"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSimplifyRoute(t *testing.T) {
	// A straight line of 101 points about 11 m apart, with a 200 m detour in the middle and a
	// repeated point: the line collapses to its ends plus the detour.
	var path []latLng
	for i := range 101 {
		p := latLng{41.0, 29.0 + float64(i)*0.0001}
		if i == 50 {
			p.lat += 0.0018
		}
		path = append(path, p)
		if i == 10 {
			path = append(path, p)
		}
	}
	got := simplifyRoute(path, 50, 400)
	if len(got) != 5 || got[0] != path[0] || got[len(got)-1] != path[len(path)-1] {
		t.Fatalf("got %d points: %v", len(got), got)
	}
	// The point cap thins evenly and keeps both ends.
	zig := make([]latLng, 1000)
	for i := range zig {
		zig[i] = latLng{41.0 + float64(i%2)*0.01, 29.0 + float64(i)*0.001}
	}
	capped := simplifyRoute(zig, 50, 400)
	if len(capped) != 400 || capped[0] != zig[0] || capped[399] != zig[999] {
		t.Fatalf("capped to %d points", len(capped))
	}
}
