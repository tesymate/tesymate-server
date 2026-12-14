package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Range parameters are validated before the store is touched, so a Server without a database
// is enough to check that bad values become 400 problems.
func TestRangeValidation(t *testing.T) {
	s := &Server{}
	h := strictRange(api.HandlerWithOptions(s, api.StdHTTPServerOptions{
		BaseRouter: http.NewServeMux(),
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			problem(w, http.StatusBadRequest, "bad-request", err.Error())
		},
	}))

	tests := []struct {
		name, url, detail string
	}{
		{"drives: no offset", "/v1/cars/1/drives?from=2026-11-01T00:00:00", "from"},
		{"drives: date only", "/v1/cars/1/drives?from=2026-11-01", "from"},
		{"drives: plus not encoded", "/v1/cars/1/drives?from=2026-11-01T00:00:00+03:00", "%2B"},
		{"drives: reversed", "/v1/cars/1/drives?from=2026-12-01T00:00:00Z&to=2026-11-01T00:00:00Z", "before"},
		{"charges: equal", "/v1/cars/1/charges?from=2026-11-01T00:00:00Z&to=2026-11-01T00:00:00Z", "before"},
		{"charges: year 1900", "/v1/cars/1/charges?from=1900-01-01T00:00:00Z", "1970"},
		{"timeline: year 2200", "/v1/cars/1/timeline?to=2200-01-01T00:00:00%2B03:00", "2100"},
		{"summary: reversed", "/v1/cars/1/stats/summary?from=2026-12-01T00:00:00Z&to=2026-11-01T00:00:00Z", "before"},
		{"daily: too long", "/v1/cars/1/stats/daily?from=2024-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", "366"},
		{"daily: bad bucket", "/v1/cars/1/stats/daily?bucket=week", "bucket"},
		{"daily: month too long", "/v1/cars/1/stats/daily?bucket=month&from=2010-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", "3660"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body)
			}
			var p api.Problem
			if err := json.NewDecoder(rec.Body).Decode(&p); err != nil || p.Detail == nil {
				t.Fatalf("problem body: %v", err)
			}
			if !strings.Contains(*p.Detail, tc.detail) {
				t.Errorf("detail %q does not mention %q", *p.Detail, tc.detail)
			}
		})
	}
}

func TestStrictRangeAcceptsInstants(t *testing.T) {
	reached := false
	h := strictRange(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	for _, q := range []string{
		"",
		"from=2026-11-01T00:00:00Z",
		"from=2026-11-01T00:00:00%2B03:00&to=2026-12-01T00:00:00.5-05:00",
		"cursor=abc&limit=10",
	} {
		reached = false
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/cars/1/drives?"+q, nil))
		if !reached {
			t.Errorf("%q: rejected with %d %s", q, rec.Code, rec.Body)
		}
	}
}
