package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/notify"
	"github.com/tesymate/tesymate-server/internal/pairing"
)

// Pairings is what the easy-pairing endpoints need; *pairing.Store implements it.
type Pairings interface {
	Start(ctx context.Context, publicKey []byte, deviceName, client string) (pairing.Started, error)
	Claim(ctx context.Context, claimID string) (approved bool, sealedKey string, expiresAt time.Time, err error)
}

// CreatePairing needs no API key (see `public` in middleware.go).
func (s *Server) CreatePairing(w http.ResponseWriter, r *http.Request) {
	if s.Pairings == nil {
		problem(w, http.StatusNotFound, "not-found", "easy pairing is not available on this server")
		return
	}
	client, _ := r.Context().Value(clientCtxKey{}).(string)
	if s.Limits != nil && s.Limits.Pairing != nil && client != "" {
		if ok, wait := s.Limits.Pairing.Allow(client); !ok {
			tooMany(w, wait, "rate-limited", "too many pairing codes from this address; wait a little")
			return
		}
	}
	var in api.PairingInput
	if !decodeBody(w, r, &in) {
		return
	}
	pub, err := notify.ParseDevicePublicKey(in.PublicKey)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "public_key: "+err.Error())
		return
	}
	name := ""
	if in.DeviceName != nil {
		name = *in.DeviceName
	}
	p, err := s.Pairings.Start(r.Context(), pub, name, client)
	if errors.Is(err, pairing.ErrBusy) {
		w.Header().Set("Retry-After", "60")
		problem(w, http.StatusServiceUnavailable, "pairing-busy", err.Error()+"; try again in a minute")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, api.Pairing{Id: p.ClaimID, Code: pairing.FormatCode(p.Code), ExpiresAt: p.ExpiresAt})
}

// ClaimPairing needs no API key; the claim handle is the secret.
func (s *Server) ClaimPairing(w http.ResponseWriter, r *http.Request) {
	if s.Pairings == nil {
		problem(w, http.StatusNotFound, "not-found", "easy pairing is not available on this server")
		return
	}
	var in api.PairingClaimInput
	if !decodeBody(w, r, &in) {
		return
	}
	id := strings.TrimSpace(in.Id)
	if id == "" || len(id) > 100 {
		problem(w, http.StatusBadRequest, "bad-request", "id must be 1 to 100 characters")
		return
	}
	approved, sealed, exp, err := s.Pairings.Claim(r.Context(), id)
	if errors.Is(err, pairing.ErrNotFound) {
		problem(w, http.StatusNotFound, "pairing-not-found", "this pairing expired or was already used; start a new one")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := api.PairingClaim{Status: "pending", ExpiresAt: &exp}
	if approved {
		out.Status, out.Key = "approved", &sealed
	}
	writeJSON(w, http.StatusOK, out)
}
