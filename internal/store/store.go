// Package store reads TeslaMate's database (read-only, "public" schema).
//
// TeslaMate stores "timestamp without time zone" values in UTC. Every time
// passed as a parameter is converted with .UTC() first, and every scanned time
// is interpreted as UTC.
package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/api"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrBadCursor  = errors.New("invalid cursor")
	ErrBadRange   = errors.New("'from' must be before 'to'")
	ErrBadBound   = errors.New("'from' and 'to' must fall between 1970 and 2100")
	defaultWindow = 30 * 24 * time.Hour
)

// Supported TeslaMate migration range. Older databases miss columns we read;
// newer ones are probably fine but untested.
const (
	MinSchemaVersion    int64 = 20250613133700
	MaxTestedSchemaVers int64 = 20261102130000
)

type Store struct {
	db      *pgxpool.Pool
	speedMu sync.Mutex // serializes drive speed analysis (see FillDriveSpeed)
}

func New(db *pgxpool.Pool) *Store { return &Store{db: db} }

func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.db.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM public.schema_migrations`).Scan(&v)
	return v, err
}

// DatabaseInfo returns the PostgreSQL version ("17.5") and the size of the
// TeslaMate database in bytes.
func (s *Store) DatabaseInfo(ctx context.Context) (version string, size int64, err error) {
	err = s.db.QueryRow(ctx, `SELECT current_setting('server_version'), pg_database_size(current_database())`).
		Scan(&version, &size)
	if i := strings.IndexByte(version, ' '); i > 0 {
		version = version[:i] // drop the distribution suffix: "17.5 (Debian 17.5-1.pgdg120+1)"
	}
	return version, size, err
}

func Compatibility(v int64) string {
	switch {
	case v < MinSchemaVersion:
		return "unsupported_older"
	case v > MaxTestedSchemaVers:
		return "untested_newer"
	default:
		return "supported"
	}
}

func (s *Store) Settings(ctx context.Context) (api.Settings, error) {
	var out api.Settings
	var length, temp, pressure, rng string
	// ::text keeps this working across TeslaMate's enum type renames.
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(unit_of_length::text, 'km'), COALESCE(unit_of_temperature::text, 'C'),
		       COALESCE(unit_of_pressure::text, 'bar'), COALESCE(preferred_range::text, 'rated'), language
		FROM public.settings ORDER BY id LIMIT 1`,
	).Scan(&length, &temp, &pressure, &rng, &out.Language)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Settings{UnitOfLength: "km", UnitOfTemperature: "C", UnitOfPressure: "bar", PreferredRange: "rated"}, nil
	}
	out.UnitOfLength = api.SettingsUnitOfLength(length)
	out.UnitOfTemperature = api.SettingsUnitOfTemperature(temp)
	out.UnitOfPressure = api.SettingsUnitOfPressure(pressure)
	out.PreferredRange = api.SettingsPreferredRange(rng)
	return out, err
}

const carColumns = `id, name, vin, model, marketing_name, trim_badging, exterior_color, wheel_type, efficiency`

func scanCar(row pgx.CollectableRow) (api.Car, error) {
	var c api.Car
	var id int16
	err := row.Scan(&id, &c.Name, &c.Vin, &c.Model, &c.MarketingName, &c.TrimBadging,
		&c.ExteriorColor, &c.WheelType, &c.EfficiencyKwhPerKm)
	c.Id = int32(id)
	return c, err
}

func (s *Store) Cars(ctx context.Context) ([]api.Car, error) {
	rows, err := s.db.Query(ctx, `SELECT `+carColumns+` FROM public.cars ORDER BY display_priority NULLS LAST, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanCar)
}

func (s *Store) Car(ctx context.Context, id int32) (api.Car, error) {
	rows, err := s.db.Query(ctx, `SELECT `+carColumns+` FROM public.cars WHERE id = $1`, id)
	if err != nil {
		return api.Car{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanCar)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Range normalizes optional from/to bounds; the default is the last 30 days.
type Range struct{ From, To time.Time }

// Explicit bounds outside these years are rejected: they are typos or probes, and far-off values
// would only make Postgres compare against timestamps no TeslaMate row can have.
var (
	minBound = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	maxBound = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// checkBounds validates caller-supplied bounds. The generated router already rejects values that
// are not RFC 3339 date-times with an offset, so every value here carries a time zone.
func checkBounds(ts ...*time.Time) error {
	for _, t := range ts {
		if t != nil && (t.Before(minBound) || t.After(maxBound)) {
			return ErrBadBound
		}
	}
	return nil
}

func NewRange(from, to *time.Time, now time.Time) (Range, error) {
	if err := checkBounds(from, to); err != nil {
		return Range{}, err
	}
	r := Range{To: now.UTC(), From: now.UTC().Add(-defaultWindow)}
	if to != nil {
		r.To = to.UTC()
		if from == nil {
			r.From = r.To.Add(-defaultWindow)
		}
	}
	if from != nil {
		r.From = from.UTC()
	}
	if !r.From.Before(r.To) {
		return r, ErrBadRange
	}
	return r, nil
}

// OpenRange is like Range but unbounded when the caller passes nothing; used for lists.
func OpenRange(from, to *time.Time) (Range, error) {
	if err := checkBounds(from, to); err != nil {
		return Range{}, err
	}
	r := Range{From: time.Unix(0, 0).UTC(), To: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}
	if from != nil {
		r.From = from.UTC()
	}
	if to != nil {
		r.To = to.UTC()
	}
	if !r.From.Before(r.To) {
		return r, ErrBadRange
	}
	return r, nil
}

// Cursor is a keyset position: rows strictly older than (T, ID).
type Cursor struct {
	T  time.Time
	ID int64
}

func (c Cursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d:%d", c.T.UnixMicro(), c.ID))
}

func DecodeCursor(s *string) (*Cursor, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(*s)
	if err != nil {
		return nil, ErrBadCursor
	}
	ts, id, ok := strings.Cut(string(b), ":")
	if !ok {
		return nil, ErrBadCursor
	}
	us, err1 := strconv.ParseInt(ts, 10, 64)
	n, err2 := strconv.ParseInt(id, 10, 64)
	if err1 != nil || err2 != nil {
		return nil, ErrBadCursor
	}
	return &Cursor{T: time.UnixMicro(us).UTC(), ID: n}, nil
}

// keysetArgs returns ($cursorTime, $cursorID) placeholders' values; with no cursor
// it returns a position after every row.
func keysetArgs(c *Cursor) (time.Time, int64) {
	if c == nil {
		return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 0
	}
	return c.T, c.ID
}

// placeLabel prefers the geofence name, then "<name or road no>, <city>".
func placeLabel(geofence, address string) string {
	return fmt.Sprintf(`COALESCE(%s.name, %s)`, geofence, addressLabel(address))
}

// addressLabel is placeLabel without the geofence: "Name or Road No, City", or NULL.
func addressLabel(address string) string {
	return fmt.Sprintf(`NULLIF(CONCAT_WS(', ',
		COALESCE(%[1]s.name, NULLIF(CONCAT_WS(' ', %[1]s.road, %[1]s.house_number), '')),
		COALESCE(%[1]s.city, %[1]s.county)), '')`, address)
}

func ptr[T any](v T) *T { return &v }
