package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/migrate"
)

// Database tests run only when TESYMATE_TEST_DATABASE_URL points at a disposable PostgreSQL
// database; they drop and recreate the public and tesymate schemas. For example:
//
//	docker run -d --name tesymate-testdb -e POSTGRES_PASSWORD=test -p 55432:5432 postgres:17-alpine
//	TESYMATE_TEST_DATABASE_URL=postgres://postgres:test@localhost:55432/postgres go test ./internal/store/

// teslaMateSubset holds the TeslaMate columns these tests read.
const teslaMateSubset = `
CREATE TABLE public.schema_migrations (version bigint PRIMARY KEY);
CREATE TABLE public.cars (id smallserial PRIMARY KEY, efficiency double precision, name text, vin text, model text,
    marketing_name text, trim_badging text, exterior_color text, wheel_type text, display_priority smallint);
CREATE TABLE public.geofences (id serial PRIMARY KEY, name text NOT NULL);
CREATE TABLE public.addresses (id serial PRIMARY KEY, name text, road text, house_number text, city text, county text);
CREATE TABLE public.positions (id serial PRIMARY KEY, date timestamp, drive_id integer, battery_level smallint,
    latitude numeric, longitude numeric, speed smallint, power smallint, elevation smallint,
    inside_temp numeric, outside_temp numeric);
CREATE TABLE public.drives (id serial PRIMARY KEY, car_id smallint NOT NULL, start_date timestamp NOT NULL,
    end_date timestamp, duration_min smallint, distance double precision,
    start_geofence_id integer, start_address_id integer, end_geofence_id integer, end_address_id integer,
    start_position_id integer, end_position_id integer,
    start_rated_range_km numeric, end_rated_range_km numeric,
    speed_max smallint, power_max smallint, outside_temp_avg numeric, ascent smallint, descent smallint);
CREATE TABLE public.charging_processes (id serial PRIMARY KEY, car_id smallint NOT NULL, start_date timestamp NOT NULL,
    end_date timestamp, duration_min smallint, geofence_id integer, address_id integer, position_id integer,
    start_battery_level smallint, end_battery_level smallint, charge_energy_added numeric,
    charge_energy_used numeric, cost numeric, outside_temp_avg numeric,
    start_rated_range_km numeric(6,2), end_rated_range_km numeric(6,2));
CREATE TABLE public.charges (id serial PRIMARY KEY, charging_process_id integer, date timestamp,
    battery_level smallint, charger_power smallint, charger_voltage smallint, charger_actual_current smallint,
    charger_phases smallint, charge_energy_added numeric, outside_temp numeric,
    fast_charger_present boolean, fast_charger_brand text, fast_charger_type text, conn_charge_cable text);
INSERT INTO public.cars (efficiency, name, vin) VALUES (0.15, 'Car', 'VIN1'), (0.15, 'Other', 'VIN2');
INSERT INTO public.geofences (name) VALUES ('Work'), ('Campsite');
`

func testStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TESYMATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TESYMATE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, `DROP SCHEMA IF EXISTS tesymate CASCADE; DROP SCHEMA public CASCADE; CREATE SCHEMA public;`+teslaMateSubset); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	return New(db), db
}

var day = time.Date(2026, 7, 10, 8, 0, 0, 0, time.UTC)

func addDrive(t *testing.T, db *pgxpool.Pool, car int, start time.Time, startGeofence *int, km float64) int64 {
	t.Helper()
	var id int64
	err := db.QueryRow(context.Background(), `
		INSERT INTO public.drives (car_id, start_date, end_date, duration_min, distance, start_geofence_id,
		                           start_rated_range_km, end_rated_range_km)
		VALUES ($1, $2, $3, 30, $4::float8, $5, 400, 400 - $4::float8) RETURNING id`,
		car, start, start.Add(30*time.Minute), km, startGeofence).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func addCharge(t *testing.T, db *pgxpool.Pool, car int, start time.Time, geofence *int, kwh, cost float64) int64 {
	t.Helper()
	var id int64
	err := db.QueryRow(context.Background(), `
		INSERT INTO public.charging_processes (car_id, start_date, end_date, duration_min, geofence_id, charge_energy_added, cost)
		VALUES ($1, $2, $3, 60, $4, $5, $6) RETURNING id`,
		car, start, start.Add(time.Hour), geofence, kwh, cost).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func tagNames(refs *[]api.TagRef) []string {
	out := []string{}
	if refs != nil {
		for _, r := range *refs {
			out = append(out, r.Name)
		}
	}
	return out
}

func mustTag(t *testing.T, s *Store, car int32, name string) api.Tag {
	t.Helper()
	tag, err := s.CreateTag(context.Background(), car, api.TagInput{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return tag
}

// TestTagsCampScenario walks through the scenario the feature was designed with: a Work rule,
// a hand-removed rule tag, a camping weekend tagged by range, a note and the tag summary.
func TestTagsCampScenario(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	work := 1
	campsite := 2

	before := addDrive(t, db, 1, day, &work, 12) // finished before any rule existed
	workTag := mustTag(t, s, 1, "Work")
	camp := mustTag(t, s, 1, "Camp")

	rule, err := s.CreateTagRule(ctx, 1, api.TagRuleInput{TagId: workTag.Id, Kind: "drive", Match: "start", GeofenceId: &work})
	if err != nil {
		t.Fatal(err)
	}
	if rule.PlaceLabel == nil || *rule.PlaceLabel != "Work" {
		t.Errorf("rule place label = %v, want Work", rule.PlaceLabel)
	}

	// A drive from Work after the rule gets the tag; the one before does not.
	fromWork := addDrive(t, db, 1, day.Add(24*time.Hour), &work, 15)
	if err := s.ApplyTagRules(ctx, 1); err != nil {
		t.Fatal(err)
	}
	ann, _ := s.ItemAnnotations(ctx, KindDrive, fromWork)
	if len(ann.Tags) != 1 || ann.Tags[0].Name != "Work" || *ann.Tags[0].Source != api.Rule {
		t.Fatalf("drive from work: %+v", ann.Tags)
	}
	if ann, _ := s.ItemAnnotations(ctx, KindDrive, before); len(ann.Tags) != 0 {
		t.Fatalf("drive before the rule was tagged: %+v", ann.Tags)
	}

	// Removing the rule tag by hand is final.
	if _, err := s.SetItemTags(ctx, 1, KindDrive, fromWork, []int32{}); err != nil {
		t.Fatal(err)
	}
	addDrive(t, db, 1, day.Add(26*time.Hour), nil, 3) // something new so the rules run again
	if err := s.ApplyTagRules(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if ann, _ := s.ItemAnnotations(ctx, KindDrive, fromWork); len(ann.Tags) != 0 {
		t.Fatalf("hand-removed rule tag came back: %+v", ann.Tags)
	}

	// Camping weekend: two drives and a charge, tagged by range.
	fri := day.Add(7 * 24 * time.Hour)
	out := addDrive(t, db, 1, fri, nil, 210)
	charge := addCharge(t, db, 1, fri.Add(5*time.Hour), &campsite, 38, 465)
	back := addDrive(t, db, 1, fri.Add(48*time.Hour), &campsite, 202)
	addCharge(t, db, 1, fri.Add(72*time.Hour), nil, 20, 100) // after the range
	n, err := s.ApplyTag(ctx, 1, camp.Id, Range{From: fri, To: fri.Add(49 * time.Hour)}, nil)
	if err != nil || n != 3 {
		t.Fatalf("ApplyTag = %d, %v; want 3", n, err)
	}
	if n, _ := s.ApplyTag(ctx, 1, camp.Id, Range{From: fri, To: fri.Add(49 * time.Hour)}, nil); n != 0 {
		t.Fatalf("second ApplyTag tagged %d records again", n)
	}

	if _, err := s.SetItemNote(ctx, 1, KindDrive, back, ptr("  Forest road was closed  ")); err != nil {
		t.Fatal(err)
	}
	d, err := s.Drive(ctx, 1, back, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := tagNames(d.Tags); len(got) != 1 || got[0] != "Camp" || d.Note == nil || *d.Note != "Forest road was closed" {
		t.Fatalf("drive detail tags %v note %v", got, d.Note)
	}

	sum, err := s.TagSummary(ctx, 1, camp.Id)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Drives != 2 || sum.DistanceKm != 412 || sum.Charges != 1 || sum.EnergyAddedKwh != 38 ||
		sum.Cost == nil || *sum.Cost != 465 || sum.DrivingMinutes != 60 {
		t.Fatalf("summary %+v", sum)
	}
	if !sum.FirstDate.Equal(fri) || !sum.LastDate.Equal(fri.Add(48*time.Hour+30*time.Minute)) {
		t.Fatalf("summary dates %v – %v", sum.FirstDate, sum.LastDate)
	}

	// Filters.
	all, _ := OpenRange(nil, nil)
	page, err := s.Drives(ctx, 1, all, nil, 50, TagFilter{TagIDs: []int32{camp.Id}}, PlaceFilter{})
	if err != nil || len(page.Items) != 2 || page.Items[0].Id != back || page.Items[1].Id != out {
		t.Fatalf("drives tagged Camp: %v %+v", err, page.Items)
	}
	page, _ = s.Drives(ctx, 1, all, nil, 50, TagFilter{Untagged: true}, PlaceFilter{})
	if len(page.Items) != 3 { // before, fromWork (hand-cleared), the short one
		t.Fatalf("untagged drives = %d, want 3", len(page.Items))
	}
	cpage, _ := s.Charges(ctx, 1, all, nil, 50, TagFilter{TagIDs: []int32{camp.Id}})
	if len(cpage.Items) != 1 || cpage.Items[0].Id != charge || tagNames(cpage.Items[0].Tags)[0] != "Camp" {
		t.Fatalf("charges tagged Camp: %+v", cpage.Items)
	}
	tl, err := s.Timeline(ctx, 1, all, nil, 50, nil, "", TagFilter{TagIDs: []int32{camp.Id}}, PlaceFilter{})
	if err != nil || len(tl.Items) != 3 {
		t.Fatalf("timeline for Camp: %v, %d items", err, len(tl.Items))
	}
	for _, it := range tl.Items {
		if it.Type == api.TimelineItemTypeParked {
			t.Fatal("timeline with a tag filter returned a parked period")
		}
	}
	tl, _ = s.Timeline(ctx, 1, all, nil, 50, nil, "", TagFilter{}, PlaceFilter{})
	for _, it := range tl.Items {
		if it.Type == api.TimelineItemTypeDrive && (it.Drive.Tags == nil) {
			t.Fatal("timeline drive without tags field")
		}
	}

	// apply_to_past reaches the drive that finished before any rule.
	if _, err := s.CreateTagRule(ctx, 1, api.TagRuleInput{TagId: camp.Id, Kind: "drive", Match: "start",
		GeofenceId: &work, ApplyToPast: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if ann, _ := s.ItemAnnotations(ctx, KindDrive, before); len(ann.Tags) != 1 || ann.Tags[0].Name != "Camp" {
		t.Fatalf("apply_to_past: %+v", ann.Tags)
	}

	tags, err := s.Tags(ctx, 1)
	if err != nil || len(tags) != 2 || tags[1].Name != "Camp" || tags[1].Drives != 4 || tags[1].Charges != 1 {
		t.Fatalf("tags %v %+v", err, tags)
	}

	// Deleting a tag removes its links and rules.
	if err := s.DeleteTag(ctx, 1, workTag.Id); err != nil {
		t.Fatal(err)
	}
	rules, _ := s.TagRules(ctx, 1)
	if len(rules) != 1 {
		t.Fatalf("rules after deleting Work: %d", len(rules))
	}
}

func TestTagValidation(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	work := 1
	tag := mustTag(t, s, 1, "İş")
	other := mustTag(t, s, 2, "İş") // same name on another car is fine
	drive := addDrive(t, db, 1, day, nil, 5)

	if _, err := s.CreateTag(ctx, 1, api.TagInput{Name: " İş "}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate name: %v", err)
	}
	if _, err := s.CreateTag(ctx, 1, api.TagInput{Name: "x", Color: ptr("red")}); !errors.As(err, new(InvalidError)) {
		t.Errorf("bad color: %v", err)
	}
	if _, err := s.CreateTag(ctx, 1, api.TagInput{Name: "   "}); !errors.As(err, new(InvalidError)) {
		t.Errorf("blank name: %v", err)
	}
	if _, err := s.SetItemTags(ctx, 1, KindDrive, drive, []int32{other.Id}); !errors.As(err, new(InvalidError)) {
		t.Errorf("other car's tag: %v", err)
	}
	if _, err := s.SetItemTags(ctx, 2, KindDrive, drive, []int32{other.Id}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other car's drive: %v", err)
	}
	if _, err := s.SetItemTags(ctx, 1, "parked", drive, nil); !errors.As(err, new(InvalidError)) {
		t.Errorf("unknown kind: %v", err)
	}
	if _, err := s.CreateTagRule(ctx, 1, api.TagRuleInput{TagId: tag.Id, Kind: "charge", Match: "start", GeofenceId: &work}); !errors.As(err, new(InvalidError)) {
		t.Errorf("charge rule matching start: %v", err)
	}
	if _, err := s.CreateTagRule(ctx, 1, api.TagRuleInput{TagId: tag.Id, Kind: "drive", Match: "end"}); !errors.As(err, new(InvalidError)) {
		t.Errorf("rule without a place: %v", err)
	}
	if _, err := s.UpdateTag(ctx, 1, other.Id, api.TagUpdate{Name: ptr("x")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("updating another car's tag: %v", err)
	}

	// Setting tags keeps the source of tags that stay, and a note can be cleared.
	ann, err := s.SetItemTags(ctx, 1, KindDrive, drive, []int32{tag.Id, tag.Id})
	if err != nil || len(ann.Tags) != 1 {
		t.Fatalf("set tags: %v %+v", err, ann)
	}
	if _, err := s.SetItemNote(ctx, 1, KindDrive, drive, ptr("note")); err != nil {
		t.Fatal(err)
	}
	if ann, _ := s.SetItemNote(ctx, 1, KindDrive, drive, nil); ann.Note != nil {
		t.Fatalf("note not cleared: %v", *ann.Note)
	}
}

func TestWriteScopeMigration(t *testing.T) {
	_, db := testStore(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO tesymate.api_keys (name, prefix, hash, scopes)
		VALUES ('phone', 'tsm_ab', 'x', '{read,live,write}')`); err != nil {
		t.Fatalf("write scope rejected: %v", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO tesymate.api_keys (name, prefix, hash, scopes)
		VALUES ('bad', 'tsm_cd', 'y', '{admin}')`); err == nil {
		t.Fatal("unknown scope accepted")
	}
}
