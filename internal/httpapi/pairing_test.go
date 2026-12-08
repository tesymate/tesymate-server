package httpapi

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/pairing"
	"github.com/tesymate/tesymate-server/internal/ratelimit"
)

type fakePairings struct {
	started  int
	client   string
	name     string
	approved bool
}

func (f *fakePairings) Start(_ context.Context, _ []byte, name, client string) (pairing.Started, error) {
	f.started++
	f.name, f.client = name, client
	if f.started > 2 {
		return pairing.Started{}, pairing.ErrBusy
	}
	return pairing.Started{ClaimID: "claim-1", Code: "ABCD2345", ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (f *fakePairings) Claim(_ context.Context, id string) (bool, string, time.Time, error) {
	if id != "claim-1" {
		return false, "", time.Time{}, pairing.ErrNotFound
	}
	if f.approved {
		return true, "sealed", time.Now(), nil
	}
	return false, "", time.Now().Add(time.Minute), nil
}

func pairingServer(p Pairings, l *Limits) http.Handler {
	s, _ := limitedServer(l)
	s.Pairings = p
	return s.Handler(nil)
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = "203.0.113.7:5555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func publicKeyB64(t *testing.T) string {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

func TestCreatePairingNeedsNoKey(t *testing.T) {
	f := &fakePairings{}
	h := pairingServer(f, &Limits{})
	rec := post(h, "/v1/pairings", `{"public_key":"`+publicKeyB64(t)+`","device_name":"iPhone","future_field":1}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.ID != "claim-1" || out.Code != "ABCD-2345" || f.name != "iPhone" || f.client != "203.0.113.7" {
		t.Fatalf("out=%+v fake=%+v", out, f)
	}

	if rec := post(h, "/v1/pairings", `{"public_key":"short"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad key: %d", rec.Code)
	}
	post(h, "/v1/pairings", `{"public_key":"`+publicKeyB64(t)+`"}`)
	if rec := post(h, "/v1/pairings", `{"public_key":"`+publicKeyB64(t)+`"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy: %d", rec.Code)
	}
}

func TestCreatePairingRateLimit(t *testing.T) {
	h := pairingServer(&fakePairings{}, &Limits{Pairing: ratelimit.NewBuckets(0.001, 1, 0)})
	body := `{"public_key":"` + publicKeyB64(t) + `"}`
	if rec := post(h, "/v1/pairings", body); rec.Code != http.StatusCreated {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := post(h, "/v1/pairings", body)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("second: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestClaimPairing(t *testing.T) {
	f := &fakePairings{}
	h := pairingServer(f, nil)
	rec := post(h, "/v1/pairings/claim", `{"id":"claim-1"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"pending"`) || strings.Contains(rec.Body.String(), `"key"`) {
		t.Fatalf("pending: %d %s", rec.Code, rec.Body)
	}
	f.approved = true
	rec = post(h, "/v1/pairings/claim", `{"id":"claim-1"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"approved"`) || !strings.Contains(rec.Body.String(), `"key":"sealed"`) {
		t.Fatalf("approved: %d %s", rec.Code, rec.Body)
	}
	if rec := post(h, "/v1/pairings/claim", `{"id":"other"}`); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "pairing-not-found") {
		t.Fatalf("unknown: %d %s", rec.Code, rec.Body)
	}
	if rec := post(h, "/v1/pairings/claim", `{"id":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty: %d", rec.Code)
	}
}

func TestPairingOff(t *testing.T) {
	h := pairingServer(nil, nil)
	if rec := post(h, "/v1/pairings", `{"public_key":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("off: %d", rec.Code)
	}
	// Other endpoints still need a key.
	if rec := post(h, "/v1/notifications/devices", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("auth bypassed: %d", rec.Code)
	}
}
