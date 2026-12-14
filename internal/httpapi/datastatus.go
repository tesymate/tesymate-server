package httpapi

import (
	"context"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/datastatus"
)

// dataStatus evaluates the stale-data rule for one car (feature "data_status"). It returns nil
// when the database signals cannot be read, so the state response still succeeds.
func (s *Server) dataStatus(ctx context.Context, carID int32) *api.DataStatus {
	st, ok := s.EvaluateDataStatus(ctx, carID)
	if !ok {
		return nil
	}
	return toAPIDataStatus(st)
}

// EvaluateDataStatus applies the stale-data rule; the notification engine uses it too, so the
// data_stale event and CarState.data_status always agree. ok is false when the signals cannot
// be read.
func (s *Server) EvaluateDataStatus(ctx context.Context, carID int32) (datastatus.Status, bool) {
	sig, err := s.Store.DataSignals(ctx, carID)
	if err != nil {
		s.Log.Warn("reading data signals", "car_id", carID, "err", err)
		return datastatus.Status{}, false
	}
	tok, err := s.Store.TokensUpdatedAt(ctx)
	if err != nil {
		s.Log.Warn("reading TeslaMate token time", "err", err)
	}
	in := datastatus.Inputs{
		Now:             time.Now(),
		Threshold:       s.DataStaleAfter,
		LastPosition:    sig.LastPosition,
		StateStart:      sig.StateStart,
		StateEnd:        sig.StateEnd,
		HeartbeatKnown:  s.MQTT != nil,
		TokensKnown:     tok.Known,
		TokensUpdatedAt: tok.UpdatedAt,
	}
	if sig.State != nil {
		in.State = *sig.State
	}
	if s.MQTT != nil {
		in.Heartbeat, in.Healthy = s.Hub.Heartbeat(carID)
	}
	return datastatus.Evaluate(in), true
}

func toAPIDataStatus(st datastatus.Status) *api.DataStatus {
	out := &api.DataStatus{
		Stale:           st.Stale,
		ThresholdHours:  int(st.Threshold / time.Hour),
		LastDataAt:      utc(st.LastDataAt),
		TeslamateSeenAt: utc(st.TeslaMateSeenAt),
		Since:           utc(st.Since),
	}
	if st.Reason != "" {
		r := st.Reason
		out.Reason = &r
	}
	return out
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// addTeslaAuth fills teslamate.tesla_auth (feature "tesla_auth"): whether TeslaMate is signed in
// to Tesla, so the app can explain an empty car list. The feature is always announced; the field
// is left out when private.tokens cannot be read, and the app then shows what it did before.
func (s *Server) addTeslaAuth(ctx context.Context, info *api.ServerInfo) {
	info.Features = append(info.Features, "tesla_auth")
	tok, err := s.Store.TokensUpdatedAt(ctx)
	if err != nil {
		s.Log.Warn("reading TeslaMate token time", "err", err)
		return
	}
	if a := datastatus.TeslaAuth(tok.Known, tok.UpdatedAt); a != "" {
		info.Teslamate.TeslaAuth = &a
	}
}
