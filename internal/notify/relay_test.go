package notify

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tesymate/tesymate-server/internal/problems"
)

func TestNewIdentity(t *testing.T) {
	id, key, err := NewIdentity()
	if err != nil || len(id) != 36 || id[14] != '4' || len(key) != ed25519.PrivateKeySize {
		t.Fatalf("%q %v", id, err)
	}
}

func TestLinkToken(t *testing.T) {
	id, key, _ := NewIdentity()
	r := &Relay{ServerID: id, Key: key, Now: func() time.Time { return t0 }}
	tok := r.LinkToken("dh_1")
	p, sig, ok := strings.Cut(tok, ".")
	if !ok {
		t.Fatal(tok)
	}
	s, _ := base64.RawURLEncoding.DecodeString(sig)
	if !ed25519.Verify(key.Public().(ed25519.PublicKey), []byte("tesymate-link-v1."+p), s) {
		t.Fatal("signature does not verify")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(p)
	var claims struct {
		Sid string `json:"sid"`
		Dh  string `json:"dh"`
		Exp int64  `json:"exp"`
	}
	_ = json.Unmarshal(raw, &claims)
	if claims.Sid != id || claims.Dh != "dh_1" || claims.Exp != t0.Add(10*time.Minute).Unix() {
		t.Fatalf("%+v", claims)
	}
}

// fakeRelay checks signatures like tesymate-relay and forgets the server once to exercise
// re-registration.
func fakeRelay(t *testing.T, pub ed25519.PublicKey) (*httptest.Server, *atomic.Int32) {
	var registrations atomic.Int32
	known := false
	forgot := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ts, _ := strconv.ParseInt(r.Header.Get("X-Tesymate-Timestamp"), 10, 64)
		sig, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-Tesymate-Signature"))
		if !ed25519.Verify(pub, SignatureMessage(r.Method, r.URL.Path, ts, body), sig) {
			t.Errorf("bad signature on %s", r.URL.Path)
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/servers":
			registrations.Add(1)
			known = true
			w.WriteHeader(201)
		case "/v1/events":
			if !forgot {
				forgot, known = true, false
			}
			if !known {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"type":"` + problems.Type("unknown-server") + `","detail":"register first"}`))
				return
			}
			var in struct {
				EventType string         `json:"event_type"`
				Messages  []RelayMessage `json:"messages"`
			}
			_ = json.Unmarshal(body, &in)
			res := []RelayResult{}
			for _, m := range in.Messages {
				st := ResultDelivered
				if m.DeviceHandle == "gone" {
					st = ResultUnregistered
				}
				res = append(res, RelayResult{m.DeviceHandle, st})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": res})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &registrations
}

func TestRelaySendReregisters(t *testing.T) {
	id, key, _ := NewIdentity()
	srv, regs := fakeRelay(t, key.Public().(ed25519.PublicKey))
	r := &Relay{BaseURL: srv.URL, ServerID: id, Key: key}
	res, err := r.Send(context.Background(), "e1", TypeTest, []RelayMessage{{DeviceHandle: "dh", Ciphertext: "ct"}, {DeviceHandle: "gone", Ciphertext: "ct"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Status != ResultDelivered || res[1].Status != ResultUnregistered || regs.Load() != 2 {
		t.Fatalf("%+v regs=%d", res, regs.Load())
	}
}

// The same bytes are checked by tesymate-relay (internal/relay/interop_test.go); Ed25519 is
// deterministic, so this pins the signing format on both sides.
func TestRelaySigningVector(t *testing.T) {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	k := ed25519.NewKeyFromSeed(seed)
	body := []byte(`{"id":"e1","event_type":"test","messages":[{"device_handle":"dh_x","ciphertext":"AQ"}]}`)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(k, SignatureMessage("POST", "/v1/events", 1764072000, body)))
	if sig != "h5d1knbtupFM28/DyNlAMWbG+epD1ZxgM4BQMXAjzfkm79XY81oSOUokRqQ3uulAJ4EVeNCG+WQVlkFLT7glCQ==" {
		t.Errorf("signature changed: %s", sig)
	}
	r := &Relay{ServerID: "2b0f4c1e-8a7d-4e55-9a51-3f0c6d1e9b20", Key: k, Now: func() time.Time { return time.Unix(1764072000, 0) }}
	if tok := r.LinkToken("dh_x"); tok != "eyJkaCI6ImRoX3giLCJleHAiOjE3NjQwNzI2MDAsInNpZCI6IjJiMGY0YzFlLThhN2QtNGU1NS05YTUxLTNmMGM2ZDFlOWIyMCJ9.K2KWztg3O5tH-48htOS3jrNmQRkmcPpdTuDxRN1srt1ByyT0Pn7wgvvsEfHFkGLATricy-pKs56fwGP8e_rAAg" {
		t.Errorf("link token changed: %s", tok)
	}
}
