package store

import (
	"context"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
)

// The charger filter keeps AC or DC charges and leaves drives and parked periods alone.
func TestTimelineChargerFilter(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	drive := addDrive(t, db, 1, day, nil, 20)
	ac := addCharge(t, db, 1, day.Add(2*time.Hour), nil, 10, 0)
	dc := addCharge(t, db, 1, day.Add(5*time.Hour), nil, 40, 0)
	noSamples := addCharge(t, db, 1, day.Add(8*time.Hour), nil, 5, 0) // no rows in charges: AC
	if _, err := db.Exec(ctx, `
		INSERT INTO public.charges (charging_process_id, date, charger_phases, fast_charger_present) VALUES
		($1, $3, 3, false), ($1, $3, 3, false), ($2, $3, NULL, false), ($2, $3, NULL, true)`,
		ac, dc, day); err != nil {
		t.Fatal(err)
	}
	all, _ := OpenRange(nil, nil)
	charges := func(charger string, kinds []string) (ids []int64, drives int) {
		t.Helper()
		page, err := s.Timeline(ctx, 1, all, nil, 50, kinds, charger, TagFilter{}, PlaceFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			switch it.Type {
			case api.TimelineItemTypeCharge:
				ids = append(ids, it.Charge.Id)
			case api.TimelineItemTypeDrive:
				drives++
			}
		}
		return ids, drives
	}
	only := []string{KindCharge}
	if ids, _ := charges(ChargerDC, only); len(ids) != 1 || ids[0] != dc {
		t.Fatalf("dc charges = %v, want [%d]", ids, dc)
	}
	if ids, _ := charges(ChargerAC, only); len(ids) != 2 || ids[0] != noSamples || ids[1] != ac {
		t.Fatalf("ac charges = %v, want [%d %d]", ids, noSamples, ac)
	}
	if ids, _ := charges("", only); len(ids) != 3 {
		t.Fatalf("all charges = %v, want 3", ids)
	}
	if ids, drives := charges(ChargerDC, nil); len(ids) != 1 || drives != 1 {
		t.Fatalf("dc with all kinds: charges %v, drives %d (drive %d)", ids, drives, drive)
	}
}
