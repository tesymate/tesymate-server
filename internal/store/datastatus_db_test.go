package store

import (
	"context"
	"testing"
	"time"
)

func TestDataSignalsAndTokens(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `DROP SCHEMA IF EXISTS private CASCADE;`+latestStateSchema+`ALTER TABLE public.states ADD COLUMN end_date timestamp;`); err != nil {
		t.Fatal(err)
	}

	// No rows at all: every signal is unknown, and private.tokens does not exist yet.
	sig, err := s.DataSignals(ctx, 1)
	if err != nil || sig.LastPosition != nil || sig.State != nil {
		t.Fatalf("empty = %+v, %v", sig, err)
	}
	if tok, err := s.TokensUpdatedAt(ctx); err != nil || tok.Known {
		t.Fatalf("missing table = %+v, %v", tok, err)
	}

	// One statement per Exec: with arguments pgx uses a prepared statement, which takes one command.
	if _, err := db.Exec(ctx, `
		INSERT INTO public.positions (car_id, date, latitude, longitude, ideal_battery_range_km) VALUES
			(1, $1, 41, 29, 400), (1, $2, 41, 29, NULL), (2, $3, 41, 29, 400)`,
		day.Add(-3*time.Hour), day.Add(-time.Hour), day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO public.states (car_id, state, start_date, end_date) VALUES
			(1, 'online', $1, $2), (1, 'asleep', $2, NULL)`,
		day.Add(-5*time.Hour), day.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sig, err = s.DataSignals(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sig.LastPosition == nil || !sig.LastPosition.Equal(day.Add(-3*time.Hour)) {
		t.Fatalf("last position = %v (rows without range data are skipped)", sig.LastPosition)
	}
	if sig.State == nil || *sig.State != "asleep" || !sig.StateStart.Equal(day.Add(-2*time.Hour)) || sig.StateEnd != nil {
		t.Fatalf("state = %+v", sig)
	}

	if _, err := db.Exec(ctx, `CREATE SCHEMA private; CREATE TABLE private.tokens (id serial, updated_at timestamp(0) NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.TokensUpdatedAt(ctx); err != nil || !tok.Known || tok.UpdatedAt != nil {
		t.Fatalf("signed out = %+v, %v", tok, err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO private.tokens (updated_at) VALUES ($1)`, day); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.TokensUpdatedAt(ctx); err != nil || tok.UpdatedAt == nil || !tok.UpdatedAt.Equal(day) {
		t.Fatalf("signed in = %+v, %v", tok, err)
	}
	if _, err := db.Exec(ctx, `DROP SCHEMA private CASCADE`); err != nil {
		t.Fatal(err)
	}
}
