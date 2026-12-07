package migrate

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Runs only with TESYMATE_TEST_DATABASE_URL (a disposable database). It drops the tesymate
// schema, so run the database packages one at a time: go test -p 1 ./...
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TESYMATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TESYMATE_TEST_DATABASE_URL not set")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(context.Background(), `DROP SCHEMA IF EXISTS tesymate CASCADE`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestUpFreshAndRepeated(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for range 2 { // the second run must be a no-op, as on every restart
		if err := Up(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := Latest()
	if err != nil {
		t.Fatal(err)
	}
	exists, applied, err := Applied(ctx, db)
	if err != nil || !exists || applied != latest {
		t.Fatalf("applied %v %d of %d: %v", exists, applied, latest, err)
	}
	if old, err := PreRelease(ctx, db); err != nil || old {
		t.Fatalf("fresh schema reported as pre-release: %v %v", old, err)
	}
}

// A schema left by a pre-release server is refused with instructions, and nothing is changed.
func TestUpRefusesPreReleaseSchema(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `
		CREATE SCHEMA tesymate;
		CREATE TABLE tesymate.schema_version (version integer PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now());
		INSERT INTO tesymate.schema_version (version) VALUES (14);
		CREATE TABLE tesymate.api_keys (id uuid PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := Up(ctx, db); !errors.Is(err, ErrPreReleaseSchema) {
		t.Fatalf("got %v, want ErrPreReleaseSchema", err)
	}
	var created bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('tesymate.migrations') IS NOT NULL`).Scan(&created); err != nil || created {
		t.Fatalf("migrations table created: %v %v", created, err)
	}
}
