package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DataSignals is what TeslaMate's database says about the car's latest data.
type DataSignals struct {
	// LastPosition is the newest positions row. TeslaMate writes positions only while the
	// car is awake (driving, charging or online), never while it sleeps.
	LastPosition *time.Time
	// State is the newest states row (online, asleep, offline); TeslaMate opens a new row
	// only when the state changes, so a sleeping car keeps one open row.
	State      *string
	StateStart *time.Time
	StateEnd   *time.Time
}

// DataSignals reads the newest position and state of a car.
func (s *Store) DataSignals(ctx context.Context, carID int32) (DataSignals, error) {
	var d DataSignals
	err := s.db.QueryRow(ctx, `
		SELECT
			-- Same predicate as TeslaMate's partial index (car_id, date), so this is an index probe.
			(SELECT max(date) FROM public.positions WHERE car_id = $1 AND ideal_battery_range_km IS NOT NULL),
			st.state::text, st.start_date, st.end_date
		FROM (SELECT 1) one
		LEFT JOIN LATERAL (
			SELECT state, start_date, end_date FROM public.states WHERE car_id = $1
			ORDER BY start_date DESC LIMIT 1
		) st ON true`, carID).Scan(&d.LastPosition, &d.State, &d.StateStart, &d.StateEnd)
	return d, err
}

// TokenInfo describes TeslaMate's stored Tesla API tokens (only their timestamp is read).
type TokenInfo struct {
	// Known is false when the table cannot be read (missing or no privilege).
	Known bool
	// UpdatedAt is when TeslaMate last saved the tokens; nil when it is signed out.
	UpdatedAt *time.Time
}

// TokensUpdatedAt reads when TeslaMate last saved its Tesla tokens (private.tokens). TeslaMate
// refreshes the access token at 75% of its lifetime, about every 6 hours, and saves the new pair,
// so a recent timestamp shows it is running and signed in. Signing out deletes the row.
func (s *Store) TokensUpdatedAt(ctx context.Context) (TokenInfo, error) {
	var t time.Time
	err := s.db.QueryRow(ctx, `SELECT updated_at FROM private.tokens ORDER BY updated_at DESC LIMIT 1`).Scan(&t)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return TokenInfo{Known: true}, nil
	case err != nil:
		var pg *pgconn.PgError
		// undefined_table, insufficient_privilege, invalid_schema_name: an unusual setup, not an error.
		if errors.As(err, &pg) && (pg.Code == "42P01" || pg.Code == "42501" || pg.Code == "3F000") {
			return TokenInfo{}, nil
		}
		return TokenInfo{}, err
	}
	return TokenInfo{Known: true, UpdatedAt: &t}, nil
}
