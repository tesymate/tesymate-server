package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
)

func TestAccelRuns(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `ALTER TABLE public.positions ADD COLUMN IF NOT EXISTS car_id smallint`); err != nil {
		t.Fatal(err)
	}

	launch := day.Add(2 * time.Second)
	// The car's readings: 25 km/h per second from 2 s, so 100 km/h at 6 s.
	for i, kmh := range []int{0, 0, 0, 25, 50, 75, 100, 110} {
		if _, err := db.Exec(ctx, `INSERT INTO public.positions (car_id, date, latitude, longitude, speed) VALUES (1, $1, 41, 29, $2)`,
			day.Add(time.Duration(i)*time.Second), kmh); err != nil {
			t.Fatal(err)
		}
	}

	dist, method := 62.5, "gps"
	splits := []api.AccelSplit{{Kmh: 50, Ms: 1800}}
	curve := []api.AccelPoint{{Ms: 0, Kmh: 0}, {Ms: 3950, Kmh: 100}}
	run, err := s.CreateAccelRun(ctx, 1, api.AccelRunInput{
		StartedAt: launch, TargetKmh: 100, ElapsedMs: 3950, DistanceM: &dist, Method: &method,
		Splits: &splits, Curve: &curve,
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Method != "gps" || run.DistanceM == nil || *run.DistanceM != 62.5 || run.Curve == nil || len(*run.Curve) != 2 {
		t.Fatalf("created = %+v", run)
	}
	if run.CarElapsedMs == nil || *run.CarElapsedMs != 4000 || *run.CarSamples != 5 {
		t.Fatalf("car timing = %v over %v; want 4000 over 5", run.CarElapsedMs, run.CarSamples)
	}

	// A run without the car's data, on another day; the default method.
	other, err := s.CreateAccelRun(ctx, 1, api.AccelRunInput{StartedAt: day.Add(48 * time.Hour), TargetKmh: 96.56, ElapsedMs: 4100})
	if err != nil {
		t.Fatal(err)
	}
	if other.Method != "imu_gps" || other.CarElapsedMs != nil || other.Splits != nil {
		t.Fatalf("other = %+v", other)
	}

	list, err := s.AccelRuns(ctx, 1, 50)
	if err != nil || len(list) != 2 || list[0].Id != other.Id || list[1].Curve != nil || list[1].CarElapsedMs == nil {
		t.Fatalf("list = %+v, %v (newest first, no curves)", list, err)
	}
	if list, _ := s.AccelRuns(ctx, 2, 50); len(list) != 0 {
		t.Fatalf("other car sees %d runs", len(list))
	}

	if _, err := s.CreateAccelRun(ctx, 1, api.AccelRunInput{StartedAt: day, TargetKmh: 100, ElapsedMs: 100}); !errors.As(err, new(InvalidError)) {
		t.Fatalf("too short = %v", err)
	}
	if err := s.DeleteAccelRun(ctx, 2, run.Id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete from other car = %v", err)
	}
	if err := s.DeleteAccelRun(ctx, 1, run.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AccelRun(ctx, 1, run.Id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted run = %v", err)
	}
}
