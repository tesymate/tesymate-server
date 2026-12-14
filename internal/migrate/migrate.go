// Package migrate applies Tesymate's own schema ("tesymate").
// It never touches TeslaMate's "public" schema.
package migrate

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/*.sql
var files embed.FS

// advisoryLockID guards against two server instances migrating concurrently.
const advisoryLockID = 7_318_220_001

// ErrPreReleaseSchema means the tesymate schema was created by a pre-release server, whose
// migration history was replaced by sql/0001_init.sql. Such a schema cannot be upgraded in place.
var ErrPreReleaseSchema = errors.New("the tesymate schema was created by a pre-release Tesymate server " +
	"and cannot be upgraded. Tesymate's own data (API keys, tags, notification settings) has to be set up again; " +
	"TeslaMate's data is not affected. Stop this server, run in TeslaMate's database: " +
	"DROP SCHEMA tesymate CASCADE; then start this server again and pair the phones again")

// PreRelease reports whether the database holds a pre-release tesymate schema. Pre-release
// servers recorded their migrations in tesymate.schema_version; this one uses tesymate.migrations.
func PreRelease(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (bool, error) {
	var old bool
	err := q.QueryRow(ctx, `SELECT to_regclass('tesymate.schema_version') IS NOT NULL`).Scan(&old)
	return old, err
}

func Up(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockID); err != nil {
		return fmt.Errorf("migrate: lock: %w", err)
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, advisoryLockID) //nolint:errcheck

	if old, err := PreRelease(ctx, conn); err != nil {
		return fmt.Errorf("migrate: %w", err)
	} else if old {
		return ErrPreReleaseSchema
	}

	if _, err := conn.Exec(ctx, `
		CREATE SCHEMA IF NOT EXISTS tesymate;
		CREATE TABLE IF NOT EXISTS tesymate.migrations (
			version    integer PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("migrate: bootstrap (does the database user have CREATE privilege?): %w", err)
	}

	var current int
	if err := conn.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM tesymate.migrations`).Scan(&current); err != nil {
		return err
	}

	entries, err := fs.ReadDir(files, "sql")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	for _, e := range entries {
		v, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migrate: bad file name %q", e.Name())
		}
		if v <= current {
			continue
		}
		body, err := files.ReadFile("sql/" + e.Name())
		if err != nil {
			return err
		}
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO tesymate.migrations (version) VALUES ($1)`, v)
			return err
		}); err != nil {
			return fmt.Errorf("migrate: %s: %w", e.Name(), err)
		}
	}
	return nil
}

// Latest returns the newest migration this build ships.
func Latest() (int, error) {
	entries, err := fs.ReadDir(files, "sql")
	if err != nil {
		return 0, err
	}
	latest := 0
	for _, e := range entries {
		v, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil {
			return 0, fmt.Errorf("migrate: bad file name %q", e.Name())
		}
		latest = max(latest, v)
	}
	return latest, nil
}

// Applied reads, without changing anything, whether the tesymate schema exists and the newest
// migration applied to it.
func Applied(ctx context.Context, pool *pgxpool.Pool) (exists bool, version int, err error) {
	if err = pool.QueryRow(ctx, `SELECT to_regclass('tesymate.migrations') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return exists, 0, err
	}
	err = pool.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM tesymate.migrations`).Scan(&version)
	return exists, version, err
}
