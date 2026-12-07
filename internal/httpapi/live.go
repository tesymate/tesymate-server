package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/auth"
)

const sseKeepAlive = 20 * time.Second

func (s *Server) StreamCarState(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if k, _ := auth.FromContext(r.Context()); !k.Has(auth.ScopeLive) {
		problem(w, http.StatusForbidden, "forbidden", "this API key lacks the 'live' scope")
		return
	}
	if s.MQTT == nil {
		problem(w, http.StatusNotImplemented, "live-disabled", "MQTT is disabled on this server")
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}

	// Subscribe before reading the snapshot so no change falls in between.
	patches, cancel := s.Hub.Subscribe(carID)
	defer cancel()
	// The 0-100 timer's changes travel as their own `accel` events; older apps ignore them.
	var timer <-chan api.AccelLive
	if s.Accel != nil {
		ch, cancelTimer := s.Accel.Subscribe(carID)
		defer cancelTimer()
		timer = ch
	}

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{}) // the server's WriteTimeout must not cut long-lived streams

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // disable nginx/NPM buffering
	w.WriteHeader(http.StatusOK)

	snap, err := s.currentState(r.Context(), carID)
	if err != nil {
		snap = map[string]any{"car_id": carID, "source": "database", "updated_at": time.Now().UTC()}
	}
	if err := writeEvent(w, "snapshot", snap); err != nil {
		return
	}
	_ = rc.Flush()

	tick := time.NewTicker(sseKeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case p := <-patches:
			if err := writeEvent(w, "patch", p); err != nil {
				return
			}
		case a := <-timer:
			if err := writeEvent(w, "accel", a); err != nil {
				return
			}
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

func writeEvent(w http.ResponseWriter, event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	return err
}
