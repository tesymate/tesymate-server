package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCORS(t *testing.T) {
	protected := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized) // stands in for the auth middleware
	})

	tests := []struct {
		name       string
		origins    []string
		origin     string
		preflight  bool
		wantStatus int
		wantAllow  string
		wantVary   bool
	}{
		{"wildcard preflight skips auth", []string{"*"}, "https://app.example", true, http.StatusNoContent, "*", false},
		{"wildcard request gets header", []string{"*"}, "https://app.example", false, http.StatusUnauthorized, "*", false},
		{"listed origin is reflected", []string{"https://app.example"}, "https://app.example", true, http.StatusNoContent, "https://app.example", true},
		{"unlisted origin gets nothing", []string{"https://app.example"}, "https://evil.example", true, http.StatusUnauthorized, "", false},
		{"disabled", nil, "https://app.example", true, http.StatusUnauthorized, "", false},
		{"no origin header", []string{"*"}, "", false, http.StatusUnauthorized, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			method := http.MethodGet
			if tc.preflight {
				method = http.MethodOptions
			}
			req := httptest.NewRequest(method, "/v1/me", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.preflight {
				req.Header.Set("Access-Control-Request-Method", "GET")
			}
			rec := httptest.NewRecorder()
			cors(tc.origins, protected).ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tc.wantAllow {
				t.Errorf("Allow-Origin = %q, want %q", got, tc.wantAllow)
			}
			if got := rec.Header().Get("Vary") == "Origin"; got != tc.wantVary {
				t.Errorf("Vary: Origin = %v, want %v", got, tc.wantVary)
			}
		})
	}
}
