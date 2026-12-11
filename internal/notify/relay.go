package notify

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Relay talks to tesymate-relay. The server proves who it is with an Ed25519 key it
// generated itself; the relay stores only the public key. The relay protocol is described in
// tesymate-relay/docs/relay.md.
//
// Nothing is sent to the relay until the first phone pairs for relay notifications: a server
// whose owner only uses direct channels, or no notifications at all, never contacts it.
type Relay struct {
	BaseURL  string
	Client   *http.Client
	ServerID string
	Key      ed25519.PrivateKey
	Now      func() time.Time

	mu         sync.Mutex
	registered bool
}

// RelayMessage is one message for one device: an encrypted event, or the plain-text Live
// Activity content (live_activity events only, see liveactivity.go).
type RelayMessage struct {
	DeviceHandle string            `json:"device_handle"`
	Ciphertext   string            `json:"ciphertext,omitempty"`
	LiveActivity *LiveActivityPush `json:"live_activity,omitempty"`
}

// Delivery results the relay reports per device. The list is open; unknown values count as
// a temporary failure.
const (
	ResultDelivered    = "delivered"
	ResultNotLinked    = "not_linked"   // the device unpaired from this server at the relay
	ResultUnregistered = "unregistered" // the push token is gone (app deleted); device removed
	ResultNotEntitled  = "not_entitled" // the member's plan does not include this event type
	ResultFailed       = "failed"
)

// RelayResult is the outcome for one device.
type RelayResult struct {
	DeviceHandle string `json:"device_handle"`
	Status       string `json:"status"`
}

// NewIdentity creates a server ID and key pair.
func NewIdentity() (serverID string, key ed25519.PrivateKey, err error) {
	_, key, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", nil, err
	}
	b[6] = b[6]&0x0f | 0x40 // UUID v4
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], key, nil
}

// SignatureMessage is what a signed relay request signs:
//
//	"tesymate-relay-v1\n" + method + "\n" + path + "\n" + unix seconds + "\n" + hex(SHA-256(body))
func SignatureMessage(method, path string, ts int64, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte("tesymate-relay-v1\n" + method + "\n" + path + "\n" + strconv.FormatInt(ts, 10) + "\n" + hex.EncodeToString(sum[:]))
}

// LinkToken lets a phone link its relay device to this server: the app fetches it from its own
// server (with its API key) and hands it to the relay, which checks the signature with the
// public key this server registered. It expires after ten minutes.
//
//	base64url(JSON {"sid", "dh", "exp"}) + "." + base64url(Ed25519("tesymate-link-v1." + first part))
func (r *Relay) LinkToken(deviceHandle string) string {
	payload, _ := json.Marshal(map[string]any{"sid": r.ServerID, "dh": deviceHandle, "exp": r.now().Add(10 * time.Minute).Unix()})
	p := base64.RawURLEncoding.EncodeToString(payload)
	sig := ed25519.Sign(r.Key, []byte("tesymate-link-v1."+p))
	return p + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (r *Relay) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// EnsureRegistered registers the server's public key once per process (the relay answers 200
// when it already knows the same key).
func (r *Relay) EnsureRegistered(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.registered {
		return nil
	}
	body, _ := json.Marshal(map[string]string{
		"server_id":  r.ServerID,
		"public_key": base64.StdEncoding.EncodeToString(r.Key.Public().(ed25519.PublicKey)),
	})
	if _, err := r.do(ctx, http.MethodPost, "/v1/servers", body); err != nil {
		return fmt.Errorf("registering with the relay: %w", err)
	}
	r.registered = true
	return nil
}

// Send delivers encrypted messages for one event. eventType is the only plaintext the relay
// sees about the content; it needs it to check the member's plan.
func (r *Relay) Send(ctx context.Context, id, eventType string, msgs []RelayMessage) ([]RelayResult, error) {
	return r.SendWith(ctx, id, eventType, msgs, SendOptions{})
}

// SendOptions are optional per-event push settings. Older relays ignore them.
type SendOptions struct {
	CollapseKey string        // one key for a series, so an offline phone gets only the newest
	TTL         time.Duration // how long an undelivered push stays useful; 0 is the relay default
}

// SendWith is Send with push options.
func (r *Relay) SendWith(ctx context.Context, id, eventType string, msgs []RelayMessage, opts SendOptions) ([]RelayResult, error) {
	if err := r.EnsureRegistered(ctx); err != nil {
		return nil, err
	}
	in := map[string]any{"id": id, "event_type": eventType, "messages": msgs}
	if opts.CollapseKey != "" {
		in["collapse_key"] = opts.CollapseKey
	}
	if opts.TTL > 0 {
		in["ttl"] = int(opts.TTL.Seconds())
	}
	body, _ := json.Marshal(in)
	resp, err := r.do(ctx, http.MethodPost, "/v1/events", body)
	var pe *relayError
	if errors.As(err, &pe) && pe.Slug == "unknown-server" {
		// The relay lost our registration (a reset relay database): register again, once.
		r.mu.Lock()
		r.registered = false
		r.mu.Unlock()
		if err := r.EnsureRegistered(ctx); err != nil {
			return nil, err
		}
		resp, err = r.do(ctx, http.MethodPost, "/v1/events", body)
	}
	if err != nil {
		return nil, err
	}
	var out struct {
		Results []RelayResult `json:"results"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, fmt.Errorf("relay response: %w", err)
	}
	return out.Results, nil
}

type relayError struct {
	Status int
	Slug   string
	Detail string
}

func (e *relayError) Error() string {
	return fmt.Sprintf("relay answered %d %s: %s", e.Status, e.Slug, e.Detail)
}

func (r *Relay) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(r.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	ts := r.now().Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tesymate-Server", r.ServerID)
	req.Header.Set("X-Tesymate-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Tesymate-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(r.Key, SignatureMessage(method, path, ts, body))))
	c := r.Client
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var p struct {
			Type   string `json:"type"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(b, &p)
		return nil, &relayError{Status: resp.StatusCode, Slug: p.Type[strings.LastIndex(p.Type, "/")+1:], Detail: p.Detail}
	}
	return b, nil
}
