package live

import (
	"context"
	"maps"
	"time"
)

// persistedKeys are the fields worth keeping across restarts: physical state that changes
// rarely and that TeslaMate publishes only on change. Volatile fields (shift state, speed,
// charger power, car state) are left out on purpose: a stale "D" or "Charging" after a restart
// would be worse than an unknown value.
var persistedKeys = map[string]bool{
	"locked": true, "sentry_mode": true,
	"doors_open": true, "windows_open": true, "trunk_open": true, "frunk_open": true,
	"doors": true, "windows": true, "tpms_soft_warning": true,
	"charge_limit_soc": true, "charge_port_door_open": true, "plugged_in": true,
	"software_version": true, "update_available": true, "update_version": true,
}

// Persisted returns the persistable fields of every car whose persistable fields changed since
// the last call, and marks them clean.
func (h *Hub) Persisted() map[int32]map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[int32]map[string]any{}
	for id, cs := range h.cars {
		if !cs.dirty {
			continue
		}
		cs.dirty = false
		m := map[string]any{}
		for k, v := range cs.fields {
			if persistedKeys[k] {
				m[k] = v
			}
		}
		out[id] = m
	}
	return out
}

// Restore seeds fields saved by a previous run. Fields already received from MQTT are kept,
// and nothing is sent to subscribers.
func (h *Hub) Restore(carID int32, fields map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cs, ok := h.cars[carID]
	if !ok {
		cs = &carState{fields: map[string]any{}}
		h.cars[carID] = cs
	}
	for k, v := range fields {
		if _, have := cs.fields[k]; !have && persistedKeys[k] {
			cs.fields[k] = v
		}
	}
}

// RunPersist saves changed fields every interval and once more when ctx ends.
func (h *Hub) RunPersist(ctx context.Context, interval time.Duration, save func(context.Context, int32, map[string]any) error, onErr func(error)) {
	flush := func(ctx context.Context) {
		for id, m := range h.Persisted() {
			if err := save(ctx, id, maps.Clone(m)); err != nil {
				onErr(err)
				h.markDirty(id)
			}
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			flush(sctx)
			cancel()
			return
		case <-t.C:
			flush(ctx)
		}
	}
}

func (h *Hub) markDirty(carID int32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cs, ok := h.cars[carID]; ok {
		cs.dirty = true
	}
}
