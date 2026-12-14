package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/ratelimit"
)

const goodKey = "tsm_good_key_0123456789"

// fakeKeys accepts one key and counts lookups, so tests can see that blocked clients never
// reach the key store.
type fakeKeys struct{ lookups int }

func (f *fakeKeys) Authenticate(_ context.Context, plaintext string) (auth.Key, error) {
	f.lookups++
	if plaintext == goodKey {
		return auth.Key{ID: "k1", Scopes: []auth.Scope{auth.ScopeRead}}, nil
	}
	return auth.Key{}, auth.ErrInvalidKey
}

func limitedServer(l *Limits) (*Server, *fakeKeys) {
	keys := &fakeKeys{}
	return &Server{Keys: keys, Limits: l, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, keys
}

// handler wraps a trivial endpoint in the same limit and auth middleware as Handler.
func (s *Server) testHandler() http.Handler {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return s.limit(s.authenticate(ok))
}

func call(h http.Handler, remote, key string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	r.RemoteAddr = remote
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func guardOnly() *Limits {
	return &Limits{Guard: ratelimit.NewGuard(ratelimit.GuardConfig{
		Limit: 3, Window: 10 * time.Minute, Block: 15 * time.Minute, MaxBlock: 24 * time.Hour})}
}

func TestBlockAfterInvalidKeys(t *testing.T) {
	s, keys := limitedServer(guardOnly())
	h := s.testHandler()
	const attacker = "203.0.113.7:4000"
	for i := range 3 {
		if rec := call(h, attacker, "tsm_wrong_key_000000000", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d, want 401", i+1, rec.Code)
		}
	}
	before := keys.lookups
	rec := call(h, attacker, "tsm_wrong_key_000000000", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	if ra, _ := strconv.Atoi(rec.Header().Get("Retry-After")); ra < 899 || ra > 900 {
		t.Fatalf("Retry-After = %q, want about 900", rec.Header().Get("Retry-After"))
	}
	if rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	// A valid key from the blocked address is rejected too, before any lookup: success does
	// not lift a block.
	if rec := call(h, attacker, goodKey, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("valid key while blocked: status %d, want 429", rec.Code)
	}
	if keys.lookups != before {
		t.Fatalf("blocked requests reached the key store (%d lookups)", keys.lookups-before)
	}
	// Other clients are unaffected.
	if rec := call(h, "198.51.100.1:4000", goodKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("other client: status %d, want 200", rec.Code)
	}
}

func TestValidKeyNeverCounts(t *testing.T) {
	s, _ := limitedServer(guardOnly())
	h := s.testHandler()
	for i := range 50 {
		if rec := call(h, "203.0.113.7:4000", goodKey, nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d: status %d", i+1, rec.Code)
		}
	}
	// Missing headers are not guesses either.
	for range 10 {
		call(h, "203.0.113.7:4000", "", nil)
	}
	if rec := call(h, "203.0.113.7:4000", goodKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
}

func TestSpoofedForwardedForIsIgnored(t *testing.T) {
	proxies, _ := ratelimit.ParseTrustedProxies([]string{"127.0.0.1"})
	l := guardOnly()
	l.Proxies = proxies
	s, _ := limitedServer(l)
	h := s.testHandler()

	// An attacker rotating X-Forwarded-For from an untrusted address still gets blocked.
	for i := range 4 {
		call(h, "203.0.113.7:4000", "tsm_wrong_key_000000000", map[string]string{"X-Forwarded-For": "10.9.9." + strconv.Itoa(i)})
	}
	if rec := call(h, "203.0.113.7:4000", goodKey, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	// Behind the trusted proxy each real client is tracked on its own.
	for range 4 {
		call(h, "127.0.0.1:5000", "tsm_wrong_key_000000000", map[string]string{"X-Forwarded-For": "198.51.100.66"})
	}
	if rec := call(h, "127.0.0.1:5000", goodKey, map[string]string{"X-Forwarded-For": "198.51.100.1"}); rec.Code != http.StatusOK {
		t.Fatalf("owner behind proxy: status %d, want 200", rec.Code)
	}
	if rec := call(h, "127.0.0.1:5000", goodKey, map[string]string{"X-Forwarded-For": "198.51.100.66"}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attacker behind proxy: status %d, want 429", rec.Code)
	}
}

func TestRateLimits(t *testing.T) {
	s, _ := limitedServer(&Limits{
		PerIP:  ratelimit.NewBuckets(1, 5, 0),
		PerKey: ratelimit.NewBuckets(1, 8, 0),
	})
	h := s.testHandler()
	for i := range 5 {
		if rec := call(h, "203.0.113.7:4000", goodKey, nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d: status %d", i+1, rec.Code)
		}
	}
	rec := call(h, "203.0.113.7:4000", goodKey, nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("per-IP: status %d Retry-After %q, want 429 and 1", rec.Code, rec.Header().Get("Retry-After"))
	}
	// The same key from a second address has 3 tokens left of its 8.
	for i := range 3 {
		if rec := call(h, "198.51.100.1:4000", goodKey, nil); rec.Code != http.StatusOK {
			t.Fatalf("second address request %d: status %d", i+1, rec.Code)
		}
	}
	if rec := call(h, "198.51.100.1:4000", goodKey, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("per-key: status %d, want 429", rec.Code)
	}
}

func TestLimitsDisabled(t *testing.T) {
	s, _ := limitedServer(nil)
	h := s.testHandler()
	for range 30 {
		call(h, "203.0.113.7:4000", "tsm_wrong_key_000000000", nil)
	}
	if rec := call(h, "203.0.113.7:4000", goodKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	for d, want := range map[time.Duration]int{0: 1, 200 * time.Millisecond: 1, 1500 * time.Millisecond: 2, 15 * time.Minute: 900} {
		if got := retryAfterSeconds(d); got != want {
			t.Errorf("retryAfterSeconds(%v) = %d, want %d", d, got, want)
		}
	}
}
