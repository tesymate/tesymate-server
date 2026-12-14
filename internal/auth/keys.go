// Package auth manages API keys and authenticates requests.
//
// Keys look like "tsm_<43 base64url chars>" (256 bits of entropy). Because the
// key is high-entropy random data, a single SHA-256 is sufficient for storage;
// slow password hashes (bcrypt/argon2) protect low-entropy human passwords and
// would only add latency to every request here.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const keyPrefix = "tsm_"

// keyLen is the length of every key Create returns: the prefix and 32 random bytes in base64url.
const keyLen = len(keyPrefix) + 43

// wellFormed reports whether plaintext has the shape of a key: a three-letter lowercase prefix,
// an underscore and 43 base64url characters. It does not insist on keyPrefix, so keys made by
// an earlier build with another prefix keep working; the hash lookup decides the rest.
func wellFormed(plaintext string) bool {
	if len(plaintext) != keyLen || plaintext[3] != '_' {
		return false
	}
	for i, c := range plaintext {
		switch {
		case i < 3 && 'a' <= c && c <= 'z', i == 3:
		case i > 3 && ('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_'):
		default:
			return false
		}
	}
	return true
}

type Scope string

const (
	ScopeRead     Scope = "read"
	ScopeLive     Scope = "live"
	ScopeCommands Scope = "commands"
	ScopeWrite    Scope = "write" // tags, notes and rules
)

var AllScopes = []Scope{ScopeRead, ScopeLive, ScopeCommands, ScopeWrite}

func ParseScopes(s string) ([]Scope, error) {
	var out []Scope
	for _, p := range strings.Split(s, ",") {
		sc := Scope(strings.TrimSpace(p))
		if sc == "" {
			continue
		}
		if !slices.Contains(AllScopes, sc) {
			return nil, fmt.Errorf("unknown scope %q (valid: read, live, commands, write)", sc)
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("at least one scope is required")
	}
	return out, nil
}

type Key struct {
	ID         string
	Name       string
	Prefix     string
	Scopes     []Scope
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

func (k Key) Has(s Scope) bool { return slices.Contains(k.Scopes, s) }

var ErrInvalidKey = errors.New("invalid or revoked API key")

type cached struct {
	key     Key
	expires time.Time
}

// Store persists keys in tesymate.api_keys and caches successful lookups
// briefly so authentication does not hit the database on every request.
type Store struct {
	db  *pgxpool.Pool
	ttl time.Duration

	mu       sync.Mutex
	cache    map[[32]byte]cached
	lastSeen map[string]time.Time
}

func NewStore(db *pgxpool.Pool, ttl time.Duration) *Store {
	return &Store{db: db, ttl: ttl, cache: map[[32]byte]cached{}, lastSeen: map[string]time.Time{}}
}

// Create generates a new key. The plaintext is returned once and never stored.
func (s *Store) Create(ctx context.Context, name string, scopes []Scope) (plaintext string, k Key, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", k, err
	}
	plaintext = keyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(plaintext))

	k = Key{Name: name, Prefix: plaintext[:len(keyPrefix)+6], Scopes: scopes}
	err = s.db.QueryRow(ctx,
		`INSERT INTO tesymate.api_keys (name, prefix, hash, scopes)
		 VALUES ($1, $2, $3, $4) RETURNING id::text, created_at`,
		name, k.Prefix, sum[:], scopesToStrings(scopes),
	).Scan(&k.ID, &k.CreatedAt)
	return plaintext, k, err
}

func (s *Store) List(ctx context.Context) ([]Key, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id::text, name, prefix, scopes, created_at, last_used_at, revoked_at
		FROM tesymate.api_keys ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanKey)
}

func (s *Store) Revoke(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx,
		`UPDATE tesymate.api_keys SET revoked_at = now() WHERE id::text = $1 AND revoked_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("no active key with id %s", id)
	}
	s.mu.Lock()
	clear(s.cache) // revocation must take effect immediately in this process
	s.mu.Unlock()
	return nil
}

// Authenticate resolves a plaintext key to its record.
func (s *Store) Authenticate(ctx context.Context, plaintext string) (Key, error) {
	if !wellFormed(plaintext) {
		return Key{}, ErrInvalidKey
	}
	sum := sha256.Sum256([]byte(plaintext))
	now := time.Now()

	s.mu.Lock()
	if c, ok := s.cache[sum]; ok && now.Before(c.expires) {
		s.mu.Unlock()
		s.touch(c.key.ID, now)
		return c.key, nil
	}
	s.mu.Unlock()

	row := s.db.QueryRow(ctx, `
		SELECT id::text, name, prefix, scopes, created_at, last_used_at, revoked_at
		FROM tesymate.api_keys WHERE hash = $1 AND revoked_at IS NULL`, sum[:])
	k, err := scanKeyRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, ErrInvalidKey
	}
	if err != nil {
		return Key{}, err
	}

	s.mu.Lock()
	s.cache[sum] = cached{key: k, expires: now.Add(s.ttl)}
	s.mu.Unlock()
	s.touch(k.ID, now)
	return k, nil
}

// touch updates last_used_at at most once a minute per key, off the request path.
func (s *Store) touch(id string, now time.Time) {
	s.mu.Lock()
	if t, ok := s.lastSeen[id]; ok && now.Sub(t) < time.Minute {
		s.mu.Unlock()
		return
	}
	s.lastSeen[id] = now
	s.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = s.db.Exec(ctx, `UPDATE tesymate.api_keys SET last_used_at = $2 WHERE id::text = $1`, id, now)
	}()
}

func scanKey(row pgx.CollectableRow) (Key, error) { return scanKeyRow(row) }

func scanKeyRow(row pgx.Row) (Key, error) {
	var k Key
	var scopes []string
	err := row.Scan(&k.ID, &k.Name, &k.Prefix, &scopes, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	for _, sc := range scopes {
		k.Scopes = append(k.Scopes, Scope(sc))
	}
	// pgx returns timestamptz in time.Local; the API contract is UTC.
	k.CreatedAt = k.CreatedAt.UTC()
	k.LastUsedAt, k.RevokedAt = utc(k.LastUsedAt), utc(k.RevokedAt)
	return k, err
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func scopesToStrings(in []Scope) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = string(s)
	}
	return out
}

type ctxKey struct{}

func WithKey(ctx context.Context, k Key) context.Context { return context.WithValue(ctx, ctxKey{}, k) }

func FromContext(ctx context.Context) (Key, bool) {
	k, ok := ctx.Value(ctxKey{}).(Key)
	return k, ok
}
