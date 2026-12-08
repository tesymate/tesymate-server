package pairing

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/migrate"
	"github.com/tesymate/tesymate-server/internal/notify"
)

// Runs only with TESYMATE_TEST_DATABASE_URL (a disposable database; the tesymate schema is
// dropped and recreated), like the store tests.
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TESYMATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TESYMATE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS tesymate CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestPairingFlowDB(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	keys := auth.NewStore(pool, time.Second)
	s := NewStore(pool)

	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Start(ctx, priv.PublicKey().Bytes(), "Pixel 9\x1b", "203.0.113.7")
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(p.ExpiresAt) > CodeTTL || time.Until(p.ExpiresAt) < CodeTTL-10*time.Second {
		t.Fatalf("expires_at %v is not about %v away", p.ExpiresAt, CodeTTL)
	}

	if approved, _, _, err := s.Claim(ctx, p.ClaimID); err != nil || approved {
		t.Fatalf("before approval: approved=%v err=%v", approved, err)
	}
	if _, err := s.Approve(ctx, keys, "ABCD-2345", "", auth.AllScopes); !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrBadCode) {
		t.Fatalf("unknown code: %v", err)
	}

	a, err := s.Approve(ctx, keys, FormatCode(p.Code), "", []auth.Scope{auth.ScopeRead, auth.ScopeLive})
	if err != nil {
		t.Fatal(err)
	}
	if a.DeviceName != "Pixel 9" || a.Client != "203.0.113.7" || a.Key.Name != "Pixel 9" {
		t.Fatalf("approved = %+v", a)
	}
	if _, err := s.Approve(ctx, keys, p.Code, "", auth.AllScopes); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second approval: %v", err)
	}

	approved, sealed, _, err := s.Claim(ctx, p.ClaimID)
	if err != nil || !approved {
		t.Fatalf("after approval: approved=%v err=%v", approved, err)
	}
	if _, err := notify.Open(priv.Bytes(), sealed); err == nil {
		t.Fatal("sealed key opens with the push info string; purposes must not mix")
	}
	plain, err := notify.OpenWithInfo(SealInfo, priv.Bytes(), sealed)
	if err != nil {
		t.Fatal(err)
	}
	k, err := keys.Authenticate(ctx, string(plain))
	if err != nil || k.ID != a.Key.ID || !k.Has(auth.ScopeLive) || k.Has(auth.ScopeWrite) {
		t.Fatalf("collected key: %+v, %v", k, err)
	}
	if _, _, _, err := s.Claim(ctx, p.ClaimID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second claim: %v", err)
	}
	if _, _, _, err := s.Claim(ctx, "not-a-handle"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown handle: %v", err)
	}
}

func TestPairingExpiryDB(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	keys := auth.NewStore(pool, time.Second)
	s := NewStore(pool)
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)

	// An expired code cannot be approved.
	p, err := s.Start(ctx, priv.PublicKey().Bytes(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE tesymate.pairings SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, keys, p.Code, "", auth.AllScopes); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired code approved: %v", err)
	}

	// A key approved but never collected is revoked when the pairing is cleaned up.
	p, err = s.Start(ctx, priv.PublicKey().Bytes(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Approve(ctx, keys, p.Code, "Left behind", auth.AllScopes)
	if err != nil {
		t.Fatal(err)
	}
	if a.Key.Name != "Left behind" {
		t.Fatalf("--name ignored: %q", a.Key.Name)
	}
	if _, err := pool.Exec(ctx, `UPDATE tesymate.pairings SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(ctx, priv.PublicKey().Bytes(), "", ""); err != nil { // runs the cleanup
		t.Fatal(err)
	}
	var revoked bool
	if err := pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM tesymate.api_keys WHERE id = $1`, a.Key.ID).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("uncollected key not revoked: %v %v", revoked, err)
	}
	if _, _, _, err := s.Claim(ctx, p.ClaimID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired claim: %v", err)
	}
}

func TestPairingBusyDB(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	s := NewStore(pool)
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	for i := range MaxWaiting {
		if _, err := s.Start(ctx, priv.PublicKey().Bytes(), "", ""); err != nil {
			t.Fatalf("pairing %d: %v", i, err)
		}
	}
	if _, err := s.Start(ctx, priv.PublicKey().Bytes(), "", ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("over the cap: %v", err)
	}
}
