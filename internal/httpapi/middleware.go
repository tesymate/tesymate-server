package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/auth"
)

// Handler builds the full HTTP handler: generated routes wrapped in middleware.
func (s *Server) Handler(corsOrigins []string) http.Handler {
	mux := http.NewServeMux()
	h := api.HandlerWithOptions(s, api.StdHTTPServerOptions{
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			problem(w, http.StatusBadRequest, "bad-request", err.Error())
		},
	})
	return s.recoverer(s.logRequests(securityHeaders(cors(corsOrigins, s.limit(s.authenticate(strictRange(h)))))))
}

// strictRange rejects 'from' and 'to' values without a time zone. The generated binder also
// accepts a bare date ("2026-11-01") and reads it as UTC midnight, which is a silent off-by-hours
// for every caller outside UTC; the app always sends full instants, so ambiguity is an error.
func strictRange(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		for _, name := range []string{"from", "to"} {
			v := q.Get(name)
			if v == "" {
				continue
			}
			if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
				problem(w, http.StatusBadRequest, "bad-request",
					fmt.Sprintf("'%s' must be an RFC 3339 date-time with a time zone, e.g. 2026-11-01T00:00:00+03:00 (send '+' as %%2B)", name))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// public lists the endpoints that need no API key. The pairing endpoints are how a phone without
// a key gets one; they are rate limited on their own (Limits.Pairing) and guarded by codes the
// owner approves in the server's shell.
var public = map[string]bool{"/v1/health": true, "/v1/pairings": true, "/v1/pairings/claim": true}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tesymate"`)
			problem(w, http.StatusUnauthorized, "unauthorized", "missing 'Authorization: Bearer <key>' header")
			return
		}
		k, err := s.Keys.Authenticate(r.Context(), strings.TrimSpace(token))
		if errors.Is(err, auth.ErrInvalidKey) {
			s.authFailed(r)
			w.Header().Set("WWW-Authenticate", `Bearer realm="tesymate", error="invalid_token"`)
			problem(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !k.Has(auth.ScopeRead) {
			problem(w, http.StatusForbidden, "forbidden", "this API key lacks the 'read' scope")
			return
		}
		if !s.allowKey(w, k.ID) {
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithKey(r.Context(), k)))
	})
}

// cors lets the web app call the API from the browser; native apps are not subject to CORS.
// A wildcard is answered with "*": requests carry a bearer key, not cookies, so no
// Access-Control-Allow-Credentials is needed and responses stay cacheable across origins.
func cors(origins []string, next http.Handler) http.Handler {
	wildcard := slices.Contains(origins, "*")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (wildcard || slices.Contains(origins, origin)) {
			h := w.Header()
			if wildcard {
				h.Set("Access-Control-Allow-Origin", "*")
			} else {
				h.Set("Access-Control-Allow-Origin", origin)
				h.Add("Vary", "Origin")
			}
			h.Set("Access-Control-Expose-Headers", "Retry-After")
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int)        { w.status = code; w.ResponseWriter.WriteHeader(code) }
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter } // keeps Flush/SetWriteDeadline working

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		lvl := slog.LevelDebug
		if sw.status >= 500 {
			lvl = slog.LevelError
		} else if sw.status >= 400 {
			lvl = slog.LevelInfo
		}
		// Never log query strings or headers: they could carry credentials.
		s.Log.Log(r.Context(), lvl, "http", "method", r.Method, "path", r.URL.Path,
			"status", sw.status, "dur_ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				s.Log.Error("panic", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
				problem(w, http.StatusInternalServerError, "internal", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}
