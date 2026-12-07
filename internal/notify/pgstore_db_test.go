package notify

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/migrate"
)

// Runs only with TESYMATE_TEST_DATABASE_URL (a disposable database; see
// internal/store/tags_db_test.go). It drops and recreates the tesymate schema, like the store
// tests, so run the database packages one at a time: go test -p 1 ./...
func testPG(t *testing.T) *PGStore {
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
	if _, err := db.Exec(ctx, `DROP SCHEMA IF EXISTS tesymate CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	return &PGStore{DB: db}
}

func TestPGStore(t *testing.T) {
	s := testPG(t)
	ctx := context.Background()

	st, err := s.Settings(ctx)
	if err != nil || st.Language != "en" || len(st.Disabled) != 0 {
		t.Fatalf("defaults: %+v %v", st, err)
	}
	st = Settings{Language: "tr", Disabled: []string{TypeWindowOpen}, Switched: []string{"future_noisy"}, Timezone: "Europe/Istanbul", Params: Params{"drain_percent": 7}}
	if err := s.SaveSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Settings(ctx); got.Language != "tr" || got.Params.Get("drain_percent") != 7 || len(got.Switched) != 1 || got.Timezone != "Europe/Istanbul" || got.Enabled(TypeWindowOpen) {
		t.Fatalf("saved: %+v", got)
	}
	// A car's own settings round-trip through the cars column.
	st.SetCarEnabled(2, TypeWindowOpen, true)
	if msg := st.MergeCarParams(2, map[string]float64{"weekly_summary_day": 3}); msg != "" {
		t.Fatal(msg)
	}
	if err := s.SaveSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Settings(ctx); !got.CustomCar(2) || got.CustomCar(1) || !got.ForCar(2).Enabled(TypeWindowOpen) ||
		got.ForCar(1).Enabled(TypeWindowOpen) || got.ForCar(2).Params.Get("weekly_summary_day") != 3 || got.ForCar(2).Params.Get("drain_percent") != 7 {
		t.Fatalf("cars: %+v", got.Cars)
	}

	c, err := s.CreateChannel(ctx, Channel{Kind: KindNtfy, Name: "ntfy", Enabled: true, Config: map[string]string{"url": "https://ntfy.sh/x"}})
	if err != nil || c.ID == 0 || c.Config["url"] != "https://ntfy.sh/x" {
		t.Fatalf("%+v %v", c, err)
	}
	c.Name = "ntfy 2"
	if c, err = s.UpdateChannel(ctx, c); err != nil || c.Name != "ntfy 2" {
		t.Fatalf("%+v %v", c, err)
	}
	_ = s.ChannelResult(ctx, c.ID, errors.New("boom"))
	if got, _ := s.Channel(ctx, c.ID); got.LastError == nil || *got.LastError != "boom" {
		t.Fatalf("%+v", got)
	}
	_ = s.ChannelResult(ctx, c.ID, nil)
	if got, _ := s.Channel(ctx, c.ID); got.LastError != nil || got.LastSuccessAt == nil {
		t.Fatalf("%+v", got)
	}
	if err := s.DeleteChannel(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChannel(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}

	key := make([]byte, 32)
	key[0] = 9
	if _, err := s.SaveDevice(ctx, Device{Handle: "dh", PublicKey: key, Platform: "ios", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	key[1] = 1
	_, _ = s.SaveDevice(ctx, Device{Handle: "dh", PublicKey: key, Platform: "ios", Name: "B", Capabilities: []string{CapLiveSession}})
	_ = s.DeviceResult(ctx, "dh", ResultDelivered)
	ds, _ := s.Devices(ctx)
	if len(ds) != 1 || ds[0].Name != "B" || ds[0].PublicKey[1] != 1 || len(ds[0].Capabilities) != 1 || *ds[0].LastStatus != ResultDelivered {
		t.Fatalf("%+v", ds)
	}

	if first, _ := s.MarkSent(ctx, "k"); !first {
		t.Error("first MarkSent false")
	}
	if first, _ := s.MarkSent(ctx, "k"); first {
		t.Error("second MarkSent true")
	}
	_ = s.SetState(ctx, "a", "1")
	_ = s.SetState(ctx, "a", "2")
	if v, _ := s.State(ctx, "a"); v != "2" {
		t.Errorf("state %q", v)
	}

	id1, k1, err := s.RelayIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id2, k2, _ := s.RelayIdentity(ctx)
	if id1 != id2 || !k1.Equal(k2) {
		t.Error("identity not stable")
	}
}
