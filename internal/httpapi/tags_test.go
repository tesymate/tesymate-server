package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tesymate/tesymate-server/internal/auth"
)

func TestCanWrite(t *testing.T) {
	for _, tc := range []struct {
		scopes []auth.Scope
		want   bool
	}{
		{[]auth.Scope{auth.ScopeRead, auth.ScopeLive}, false},
		{[]auth.Scope{auth.ScopeRead, auth.ScopeWrite}, true},
	} {
		r := httptest.NewRequest(http.MethodPut, "/", nil)
		r = r.WithContext(auth.WithKey(r.Context(), auth.Key{Scopes: tc.scopes}))
		w := httptest.NewRecorder()
		if got := canWrite(w, r); got != tc.want {
			t.Errorf("%v: canWrite = %v, want %v", tc.scopes, got, tc.want)
		}
		if !tc.want && w.Code != http.StatusForbidden {
			t.Errorf("%v: status %d, want 403", tc.scopes, w.Code)
		}
	}
}

// A newer app may send fields this server does not know; they must not cause a 400.
func TestDecodeBodyIgnoresUnknownFields(t *testing.T) {
	var in struct {
		Name string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"Camp","icon":"tent"}`))
	w := httptest.NewRecorder()
	if !decodeBody(w, r, &in) || in.Name != "Camp" {
		t.Fatalf("decodeBody rejected unknown field: %d %s", w.Code, w.Body)
	}
}
