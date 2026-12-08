package httpapi

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/tesymate/tesymate-server/internal/ratelimit"
)

// Limits protects the API from key guessing and floods. Any nil part is turned off.
type Limits struct {
	Proxies ratelimit.TrustedProxies
	Guard   *ratelimit.Guard   // blocks clients after repeated authentication failures
	PerIP   *ratelimit.Buckets // request rate per client address
	PerKey  *ratelimit.Buckets // request rate per API key
	Pairing *ratelimit.Buckets // new pairing codes per client address (POST /v1/pairings)

	warnOnce sync.Once
}

type clientCtxKey struct{}

// limit runs before authentication: a blocked or flooding client is answered without touching
// the key store. CORS preflights never get here (cors answers them), so a browser always gets
// the CORS headers it needs to read the 429.
func (s *Server) limit(next http.Handler) http.Handler {
	l := s.Limits
	if l == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr, ignored := l.Proxies.ClientAddr(r)
		if ignored {
			l.warnOnce.Do(func() {
				s.Log.Warn("request carries X-Forwarded-For or X-Real-IP from a peer outside TRUSTED_PROXIES; "+
					"the header is ignored and all clients behind that proxy share one address for rate limits. "+
					"Set TRUSTED_PROXIES to the proxy's address if this server runs behind a reverse proxy",
					"peer", addr.String())
			})
		}
		if !addr.IsValid() {
			next.ServeHTTP(w, r) // no usable address (e.g. a unix socket): nothing to key on
			return
		}
		client := ratelimit.ClientKey(addr)
		if l.Guard != nil {
			if left, blocked := l.Guard.Blocked(client); blocked {
				tooMany(w, left, "too-many-auth-failures",
					"too many requests with an invalid API key from this address; try again later")
				return
			}
		}
		if l.PerIP != nil {
			if ok, wait := l.PerIP.Allow(client); !ok {
				tooMany(w, wait, "rate-limited", "too many requests from this address; slow down")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientCtxKey{}, client)))
	})
}

// authFailed counts an invalid key against the client and logs a new block. The attempted key
// is never logged.
func (s *Server) authFailed(r *http.Request) {
	if s.Limits == nil || s.Limits.Guard == nil {
		return
	}
	client, _ := r.Context().Value(clientCtxKey{}).(string)
	if client == "" {
		return
	}
	if d, blocked := s.Limits.Guard.Fail(client); blocked {
		s.Log.Warn("blocked client after repeated invalid API keys",
			"client", client, "reason", "invalid_api_key", "duration", d.String())
	}
}

// allowKey applies the per-key rate limit; it writes the 429 itself.
func (s *Server) allowKey(w http.ResponseWriter, keyID string) bool {
	if s.Limits == nil || s.Limits.PerKey == nil {
		return true
	}
	if ok, wait := s.Limits.PerKey.Allow(keyID); !ok {
		tooMany(w, wait, "rate-limited", "too many requests with this API key; slow down")
		return false
	}
	return true
}

func tooMany(w http.ResponseWriter, wait time.Duration, slug, detail string) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
	problem(w, http.StatusTooManyRequests, slug, detail)
}

func retryAfterSeconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}
