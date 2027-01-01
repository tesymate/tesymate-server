package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/api"
)

// One place filter keeps the same drives in the timeline, the drive list, the analytics and the map.
func TestPlaceFilter(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	// Addresses 1 and 2 are the same shop under two ids; 3 is a street address with a comma in its label.
	if _, err := db.Exec(ctx, `INSERT INTO public.addresses (name, road, house_number, city) VALUES
		('Shop', NULL, NULL, 'Town'), ('Shop', NULL, NULL, 'Town'), (NULL, 'High Street', '5', 'Town')`); err != nil {
		t.Fatal(err)
	}
	const work, shop, street = "Work", "Shop, Town", "High Street 5, Town"
	at := day
	add := func(startGeo, startAddr, endGeo, endAddr any) int64 {
		t.Helper()
		at = at.Add(3 * time.Hour)
		return addPlacedDrive(t, db, at, startGeo, startAddr, endGeo, endAddr)
	}
	// A saved place (geofence 1, "Work") covers address 3 in a, so its name wins over the address.
	a := add(1, 3, nil, 1)       // Work -> Shop
	b := add(1, nil, nil, 2)     // Work -> Shop, the other address id
	c := add(nil, 1, 1, nil)     // Shop -> Work
	d := add(nil, 3, nil, 1)     // street -> Shop
	e := add(nil, nil, nil, nil) // unknown places
	addCharge(t, db, 1, at.Add(time.Hour), ptr(1), 10, 0)

	all, _ := OpenRange(nil, nil)
	for _, tc := range []struct {
		name       string
		start, end []string
		both       bool
		want       []int64
	}{
		{"start", []string{work}, nil, false, []int64{b, a}},
		{"end", nil, []string{shop}, false, []int64{d, b, a}},
		{"start and end", []string{work}, []string{shop}, false, []int64{b, a}},
		{"other direction", []string{shop}, []string{work}, false, []int64{c}},
		{"several starts", []string{work, street}, []string{shop}, false, []int64{d, b, a}},
		{"address", []string{street}, nil, false, []int64{d}},
		{"both directions", []string{work}, []string{shop}, true, []int64{c, b, a}},
		{"both directions, several", []string{work, street}, []string{shop}, true, []int64{d, c, b, a}},
		{"both directions, start only", []string{work}, nil, true, []int64{c, b, a}},
		{"both directions, end only", nil, []string{street}, true, []int64{d}},
		{"no match", []string{"Nowhere"}, nil, false, []int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := PlaceFilter{Start: tc.start, End: tc.end, Both: tc.both}
			tl, err := s.Timeline(ctx, 1, all, nil, 50, nil, "", TagFilter{}, f)
			if err != nil {
				t.Fatal(err)
			}
			got := []int64{}
			for _, it := range tl.Items {
				if it.Type != api.TimelineItemTypeDrive {
					t.Fatalf("timeline has a %s item", it.Type)
				}
				got = append(got, it.Drive.Id)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("timeline %v, want %v", got, tc.want)
			}
			page, err := s.Drives(ctx, 1, all, nil, 50, TagFilter{}, f)
			if err != nil {
				t.Fatal(err)
			}
			got = []int64{}
			for _, x := range page.Items {
				got = append(got, x.Id)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("drives %v, want %v", got, tc.want)
			}
			m, err := s.DriveMap(ctx, 1, all, 50, TagFilter{}, f)
			if err != nil || len(m.Drives) != len(tc.want) {
				t.Fatalf("map: %d drives, err %v", len(m.Drives), err)
			}
			q := AnalyticsQuery{Loc: time.UTC, Bucket: BucketMonth, Places: f}
			an, err := s.DriveAnalytics(ctx, 1, q, at.Add(24*time.Hour))
			if err != nil || an.Totals.Drives != len(tc.want) {
				t.Fatalf("analytics: %d drives, err %v", an.Totals.Drives, err)
			}
		})
	}

	// Paging keeps the filter.
	first, err := s.Timeline(ctx, 1, all, nil, 1, nil, "", TagFilter{}, PlaceFilter{Start: []string{work}})
	if err != nil || len(first.Items) != 1 || first.NextCursor == nil {
		t.Fatalf("first page %+v, err %v", first, err)
	}
	cur, _ := DecodeTimelineCursor(first.NextCursor)
	second, err := s.Timeline(ctx, 1, all, cur, 1, nil, "", TagFilter{}, PlaceFilter{Start: []string{work}})
	if err != nil || len(second.Items) != 1 || second.Items[0].Drive.Id != a || second.NextCursor != nil {
		t.Fatalf("second page %+v, err %v", second, err)
	}

	places, err := s.DrivePlaces(ctx, 1, all, TagFilter{})
	if err != nil {
		t.Fatal(err)
	}
	label := func(p *string) string {
		if p == nil {
			return "?"
		}
		return *p
	}
	counts := map[string]int{}
	for _, r := range places.Routes {
		counts[label(r.Start)+" > "+label(r.End)] = r.Drives
	}
	if len(counts) != 4 || counts["Work > Shop, Town"] != 2 || counts["Shop, Town > Work"] != 1 ||
		counts["High Street 5, Town > Shop, Town"] != 1 || counts["? > ?"] != 1 || places.Routes[0].Drives != 2 {
		t.Fatalf("places %v (drive without places %d)", counts, e)
	}
	early, _ := OpenRange(nil, ptr(day.Add(4*time.Hour)))
	if places, _ = s.DrivePlaces(ctx, 1, early, TagFilter{}); len(places.Routes) != 1 {
		t.Fatalf("range: %d pairs, want 1", len(places.Routes))
	}
}

// One place keeps the same charges and parked periods in the timeline, the analytics and the map.
func TestStopPlaceFilter(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	// Addresses 1 and 2 are the same shop under two ids; 3 is a street address with a comma in its label.
	if _, err := db.Exec(ctx, `INSERT INTO public.addresses (name, road, house_number, city) VALUES
		('Shop', NULL, NULL, 'Town'), ('Shop', NULL, NULL, 'Town'), (NULL, 'High Street', '5', 'Town')`); err != nil {
		t.Fatal(err)
	}
	const work, shop, street = "Work", "Shop, Town", "High Street 5, Town"
	at := day
	// stop is a drive that ends at a place, and a charge while the car is parked there.
	stop := func(geo, addr any) (park, charge int64) {
		t.Helper()
		at = at.Add(4 * time.Hour)
		park = addPlacedDrive(t, db, at, nil, nil, geo, addr)
		charge = addCharge(t, db, 1, at.Add(time.Hour), nil, 10, 0)
		if _, err := db.Exec(ctx, `UPDATE public.charging_processes SET geofence_id = $2, address_id = $3 WHERE id = $1`, charge, geo, addr); err != nil {
			t.Fatal(err)
		}
		return park, charge
	}
	// A saved place (geofence 1, "Work") covers address 3 in the first stop, so its name wins.
	p1, c1 := stop(1, 3)
	p2, c2 := stop(nil, 1)
	p3, c3 := stop(nil, 2)
	p4, c4 := stop(nil, 3)
	p5, c5 := stop(nil, nil)
	// Another car at the same place never shows up.
	if _, err := db.Exec(ctx, `UPDATE public.drives SET end_geofence_id = 1 WHERE id = $1`, addDrive(t, db, 2, day, nil, 5)); err != nil {
		t.Fatal(err)
	}
	addCharge(t, db, 2, day.Add(time.Hour), ptr(1), 7, 0)

	all, _ := OpenRange(nil, nil)
	now := at.Add(24 * time.Hour)
	for _, tc := range []struct {
		name           string
		at             []string
		parks, charges []int64
	}{
		{"none", nil, []int64{p5, p4, p3, p2, p1}, []int64{c5, c4, c3, c2, c1}},
		{"saved place", []string{work}, []int64{p1}, []int64{c1}},
		{"two address ids", []string{shop}, []int64{p3, p2}, []int64{c3, c2}},
		{"address", []string{street}, []int64{p4}, []int64{c4}},
		{"several", []string{work, street}, []int64{p4, p1}, []int64{c4, c1}},
		{"no match", []string{"Nowhere"}, []int64{}, []int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tl, err := s.Timeline(ctx, 1, all, nil, 50, nil, "", TagFilter{}, PlaceFilter{At: tc.at})
			if err != nil {
				t.Fatal(err)
			}
			parks, charges, drives := []int64{}, []int64{}, 0
			for _, it := range tl.Items {
				switch it.Type {
				case api.TimelineItemTypeParked:
					parks = append(parks, it.Parked.DriveId)
				case api.TimelineItemTypeCharge:
					charges = append(charges, it.Charge.Id)
				default:
					drives++
				}
			}
			if !slices.Equal(parks, tc.parks) || !slices.Equal(charges, tc.charges) || (drives > 0) != (tc.at == nil) {
				t.Fatalf("timeline: parks %v, charges %v, %d drives; want %v, %v", parks, charges, drives, tc.parks, tc.charges)
			}
			q := AnalyticsQuery{Loc: time.UTC, Bucket: BucketMonth, Places: PlaceFilter{At: tc.at}}
			ca, err := s.ChargeAnalytics(ctx, 1, q, now)
			if err != nil || ca.Totals.Charges != len(tc.charges) {
				t.Fatalf("charge analytics: %d, err %v", ca.Totals.Charges, err)
			}
			pa, err := s.ParkedAnalytics(ctx, 1, q, now)
			if err != nil || pa.Totals.Parks != len(tc.parks) {
				t.Fatalf("parked analytics: %d, err %v", pa.Totals.Parks, err)
			}
			cm, err := s.ChargeMap(ctx, 1, all, 50, "", TagFilter{}, tc.at)
			if err != nil || len(cm.Charges) != len(tc.charges) {
				t.Fatalf("charge map: %d, err %v", len(cm.Charges), err)
			}
			pm, err := s.ParkedMap(ctx, 1, all, 50, tc.at)
			if err != nil || len(pm.Parks) != len(tc.parks) {
				t.Fatalf("parked map: %d, err %v", len(pm.Parks), err)
			}
			// The filter must not change how long a stay was: the next drive may end elsewhere.
			for _, p := range pm.Parks {
				if p.EndDate != nil && p.DurationMin != 210 {
					t.Fatalf("park %d lasts %d min, want 210", p.DriveId, p.DurationMin)
				}
			}
		})
	}

	// With a start place too, drives keep to theirs and the rest to this one.
	tl, err := s.Timeline(ctx, 1, all, nil, 50, nil, "", TagFilter{}, PlaceFilter{End: []string{street}, At: []string{work}})
	if err != nil || len(tl.Items) != 3 {
		t.Fatalf("both filters: %d items, err %v", len(tl.Items), err)
	}

	want := []api.StopPlaceCount{{Label: shop, Count: 2}, {Label: street, Count: 1}, {Label: work, Count: 1}}
	charged, err := s.ChargePlaces(ctx, 1, all, "", TagFilter{})
	if err != nil || !slices.Equal(charged.Places, want) {
		t.Fatalf("charge places %+v, err %v", charged.Places, err)
	}
	parked, err := s.ParkedPlaces(ctx, 1, all)
	if err != nil || !slices.Equal(parked.Places, want) {
		t.Fatalf("parked places %+v, err %v", parked.Places, err)
	}
	if charged, _ = s.ChargePlaces(ctx, 1, all, ChargerDC, TagFilter{}); len(charged.Places) != 0 {
		t.Fatalf("DC charge places %+v, want none", charged.Places)
	}
	early, _ := OpenRange(nil, ptr(day.Add(6*time.Hour)))
	if parked, _ = s.ParkedPlaces(ctx, 1, early); len(parked.Places) != 1 || parked.Places[0].Label != work {
		t.Fatalf("range: %+v, want Work", parked.Places)
	}
}

func TestParsePlaceFilter(t *testing.T) {
	f, err := ParsePlaceFilter(&[]string{"Work", "", "Work", "High Street 5, Town"}, nil, nil)
	if err != nil || !slices.Equal(f.Start, []string{"Work", "High Street 5, Town"}) || f.End != nil || !f.Active() || f.Both {
		t.Fatalf("filter %+v, err %v", f, err)
	}
	if f, _ := ParsePlaceFilter(&[]string{""}, nil, ptr(true)); f.Active() {
		t.Fatal("an empty value must not filter")
	}
	many := make([]string, maxFilterPlaces+1)
	for i := range many {
		many[i] = string(rune('a' + i))
	}
	if _, err := ParsePlaceFilter(nil, &many, nil); err == nil {
		t.Fatal("want an error for too many places")
	}
}

func addPlacedDrive(t *testing.T, db *pgxpool.Pool, start time.Time, startGeo, startAddr, endGeo, endAddr any) int64 {
	t.Helper()
	id := addDrive(t, db, 1, start, nil, 10)
	if _, err := db.Exec(context.Background(), `UPDATE public.drives
		SET start_geofence_id = $2, start_address_id = $3, end_geofence_id = $4, end_address_id = $5 WHERE id = $1`,
		id, startGeo, startAddr, endGeo, endAddr); err != nil {
		t.Fatal(err)
	}
	return id
}
