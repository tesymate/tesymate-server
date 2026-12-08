// Package pairing implements easy pairing: a phone connects to this server with a short code
// instead of a typed or pasted API key.
//
//  1. The app sends a fresh X25519 public key to POST /v1/pairings and gets a secret claim
//     handle and a one-minute code such as ABCD-2345.
//  2. The owner runs `tesymate-server keys pair ABCD-2345` in the server's shell. That creates
//     an API key and stores it sealed to the app's public key.
//  3. The app polls POST /v1/pairings/claim with the handle and opens the sealed key.
//
// The code only links the shell to one waiting phone; it gives nothing on its own. Only the phone
// holding the claim handle and the private key gets the API key, and the key never travels or
// rests in plaintext, so pairing over plain http does not expose it either.
// The full description is docs/pairing.md.
package pairing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/notify"
)

const (
	// CodeTTL is how long the owner has to approve a code.
	CodeTTL = time.Minute
	// ClaimTTL is how long the app has to collect the key once the code is approved. A key left
	// uncollected is revoked when the pairing is cleaned up.
	ClaimTTL = 5 * time.Minute
	// MaxWaiting caps the codes waiting for approval at the same time, so the unauthenticated
	// endpoint cannot fill the table.
	MaxWaiting = 50
	// SealInfo is the HKDF info string of the sealed key (tpe1 with its own purpose).
	SealInfo = "tesymate pair v1"
	// MaxDeviceName is the longest device name kept, in characters.
	MaxDeviceName = 60

	// Alphabet holds the code characters: capital letters and digits without I, L, O, 0 and 1,
	// which are easy to confuse when read from a phone and typed into a shell.
	Alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen  = 8
)

var (
	ErrNotFound = errors.New("no waiting pairing with this code")
	ErrBusy     = errors.New("too many pairings are waiting for approval")
	ErrBadCode  = fmt.Errorf("a pairing code has %d letters and digits, e.g. ABCD-2345", codeLen)
)

// NewCode returns a random code without its dash.
func NewCode() (string, error) {
	b := make([]byte, codeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// 31 symbols: reject bytes above the largest multiple of 31 so every symbol is equally likely.
	const limit = 256 - 256%len(Alphabet)
	out := make([]byte, 0, codeLen)
	for len(out) < codeLen {
		for _, c := range b {
			if int(c) < limit && len(out) < codeLen {
				out = append(out, Alphabet[int(c)%len(Alphabet)])
			}
		}
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
	}
	return string(out), nil
}

// FormatCode adds the dash for display: ABCD2345 → ABCD-2345.
func FormatCode(code string) string {
	if len(code) != codeLen {
		return code
	}
	return code[:4] + "-" + code[4:]
}

// NormalizeCode accepts what an owner may type (lower case, dash, spaces) and returns the stored
// form, or ErrBadCode.
func NormalizeCode(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ' || r == '\t' || unicode.Is(unicode.Pd, r) || r == '\u2212': // any dash, minus sign
		case 'a' <= r && r <= 'z':
			b.WriteRune(r - 'a' + 'A') // ASCII only; codes are not UI text
		default:
			b.WriteRune(r)
		}
	}
	code := b.String()
	if len(code) != codeLen || strings.Trim(code, Alphabet) != "" {
		return "", ErrBadCode
	}
	return code, nil
}

// CleanDeviceName keeps a name safe to print in a terminal: no control characters (an escape
// sequence could rewrite the shell's screen), trimmed, at most MaxDeviceName characters.
func CleanDeviceName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > MaxDeviceName {
		s = strings.TrimSpace(string(r[:MaxDeviceName]))
	}
	return s
}

// Keys creates and revokes API keys; *auth.Store implements it.
type Keys interface {
	Create(ctx context.Context, name string, scopes []auth.Scope) (string, auth.Key, error)
	Revoke(ctx context.Context, id string) error
}

type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db} }

// Started is a new pairing as the app sees it.
type Started struct {
	ClaimID   string // secret; only its hash is stored
	Code      string // without the dash
	ExpiresAt time.Time
}

// Start creates a pairing waiting for approval.
func (s *Store) Start(ctx context.Context, publicKey []byte, deviceName, client string) (Started, error) {
	if err := s.cleanup(ctx); err != nil {
		return Started{}, err
	}
	var waiting int
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM tesymate.pairings WHERE approved_at IS NULL AND expires_at > now()`,
	).Scan(&waiting); err != nil {
		return Started{}, err
	}
	if waiting >= MaxWaiting {
		return Started{}, ErrBusy
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Started{}, err
	}
	claimID := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(claimID))
	for range 5 {
		code, err := NewCode()
		if err != nil {
			return Started{}, err
		}
		var exp time.Time
		err = s.db.QueryRow(ctx, `
			INSERT INTO tesymate.pairings (claim_hash, code, public_key, device_name, client, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + make_interval(secs => $6))
			RETURNING expires_at`,
			sum[:], code, publicKey, CleanDeviceName(deviceName), client, CodeTTL.Seconds(),
		).Scan(&exp)
		if isUniqueViolation(err) {
			continue // the same code is waiting already; draw another
		}
		if err != nil {
			return Started{}, err
		}
		return Started{ClaimID: claimID, Code: code, ExpiresAt: exp.UTC()}, nil
	}
	return Started{}, errors.New("pairing: could not draw a free code")
}

// Claim reports a pairing's state. Once approved it returns the sealed key and deletes the
// pairing, so the key is handed out once.
func (s *Store) Claim(ctx context.Context, claimID string) (approved bool, sealedKey string, expiresAt time.Time, err error) {
	sum := sha256.Sum256([]byte(claimID))
	err = s.db.QueryRow(ctx, `
		DELETE FROM tesymate.pairings
		WHERE claim_hash = $1 AND approved_at IS NOT NULL AND expires_at > now()
		RETURNING sealed_key, expires_at`, sum[:]).Scan(&sealedKey, &expiresAt)
	if err == nil {
		return true, sealedKey, expiresAt.UTC(), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, "", time.Time{}, err
	}
	err = s.db.QueryRow(ctx, `
		SELECT expires_at FROM tesymate.pairings
		WHERE claim_hash = $1 AND approved_at IS NULL AND expires_at > now()`, sum[:]).Scan(&expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", time.Time{}, ErrNotFound
	}
	if err != nil {
		return false, "", time.Time{}, err
	}
	return false, "", expiresAt.UTC(), nil
}

// Approved describes what Approve did, for the shell.
type Approved struct {
	DeviceName string
	Client     string
	Requested  time.Time
	Key        auth.Key
}

// Approve creates an API key for the waiting pairing with this code and seals it to the app's
// public key. An empty name uses the device name the app sent.
func (s *Store) Approve(ctx context.Context, keys Keys, code, name string, scopes []auth.Scope) (Approved, error) {
	code, err := NormalizeCode(code)
	if err != nil {
		return Approved{}, err
	}
	if err := s.cleanup(ctx); err != nil {
		return Approved{}, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Approved{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var (
		id  string
		pub []byte
		a   Approved
	)
	err = tx.QueryRow(ctx, `
		SELECT id::text, public_key, device_name, client, created_at FROM tesymate.pairings
		WHERE code = $1 AND approved_at IS NULL AND expires_at > now()
		FOR UPDATE`, code).Scan(&id, &pub, &a.DeviceName, &a.Client, &a.Requested)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approved{}, ErrNotFound
	}
	if err != nil {
		return Approved{}, err
	}
	if name = strings.TrimSpace(name); name == "" {
		name = a.DeviceName
	}
	if name == "" {
		name = "Paired phone"
	}

	plaintext, k, err := keys.Create(ctx, name, scopes)
	if err != nil {
		return Approved{}, err
	}
	sealed, err := notify.SealWithInfo(SealInfo, pub, []byte(plaintext))
	if err == nil {
		_, err = tx.Exec(ctx, `
			UPDATE tesymate.pairings
			SET approved_at = now(), expires_at = now() + make_interval(secs => $2), key_id = $3, sealed_key = $4
			WHERE id = $1`, id, ClaimTTL.Seconds(), k.ID, sealed)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		// The key exists but no phone can collect it: take it back.
		_ = keys.Revoke(context.WithoutCancel(ctx), k.ID)
		return Approved{}, err
	}
	a.Key = k
	a.Requested = a.Requested.UTC()
	return a, nil
}

// cleanup deletes expired pairings and revokes keys that were approved but never collected.
func (s *Store) cleanup(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `
		WITH gone AS (
			DELETE FROM tesymate.pairings WHERE expires_at <= now() RETURNING key_id
		)
		UPDATE tesymate.api_keys SET revoked_at = now()
		WHERE id IN (SELECT key_id FROM gone WHERE key_id IS NOT NULL) AND revoked_at IS NULL`)
	return err
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}
