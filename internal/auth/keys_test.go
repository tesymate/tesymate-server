package auth

import (
	"context"
	"errors"
	"testing"
)

func TestParseScopes(t *testing.T) {
	got, err := ParseScopes(" read, live,read ")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != ScopeRead || got[1] != ScopeLive {
		t.Fatalf("got %v", got)
	}
	if _, err := ParseScopes("read,admin"); err == nil {
		t.Fatal("expected error for unknown scope")
	}
	if _, err := ParseScopes(" , "); err == nil {
		t.Fatal("expected error for empty scopes")
	}
}

func TestAuthenticateRejectsMalformedWithoutDB(t *testing.T) {
	s := NewStore(nil, 0) // a nil pool would panic if the DB were reached
	for _, k := range []string{"", "Bearer x", "tsm_short", "abc_0123456789012345678901234567890123", "TSM_0123456789012345678901234567890123456789012", "tsm_012345678901234567890123456789012345678901!"} {
		if _, err := s.Authenticate(context.Background(), k); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%q: got %v, want ErrInvalidKey", k, err)
		}
	}
}

func TestWellFormed(t *testing.T) {
	// Keys from Create, and keys an earlier build made under another three-letter prefix.
	for _, k := range []string{"tsm_0123456789abcdefABCDEF-_0123456789abcdefABC", "abc_0123456789abcdefABCDEF-_0123456789abcdefABC"} {
		if !wellFormed(k) {
			t.Errorf("%q: want well formed", k)
		}
	}
}
