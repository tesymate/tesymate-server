package live

import (
	"testing"
	"time"
)

func nextPatch(t *testing.T, ch <-chan Patch) Patch {
	t.Helper()
	select {
	case p := <-ch:
		return p
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for patch")
		return nil
	}
}

func TestUpdateProgressHiddenWhenNoUpdate(t *testing.T) {
	// The real retained topics on a car that finished installing an update.
	h := NewHub()
	h.HandleMessage("teslamate/cars/1/state", "offline")
	h.HandleMessage("teslamate/cars/1/version", "2026.44.1")
	h.HandleMessage("teslamate/cars/1/update_available", "false")
	h.HandleMessage("teslamate/cars/1/download_perc", "0")
	h.HandleMessage("teslamate/cars/1/install_perc", "1")

	snap, _ := h.Snapshot(1)
	if v, ok := snap["update_install_percent"]; !ok || v != nil {
		t.Fatalf("install percent should be nil without an update, got %v", v)
	}
	if v, ok := snap["update_download_percent"]; !ok || v != nil {
		t.Fatalf("download percent should be nil without an update, got %v", v)
	}
	if snap["software_version"] != "2026.44.1" {
		t.Fatalf("bad version %v", snap["software_version"])
	}
}

func TestUpdateProgressLifecycle(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe(1)
	defer cancel()

	h.HandleMessage("teslamate/cars/1/update_available", "true")
	nextPatch(t, ch)
	h.HandleMessage("teslamate/cars/1/download_perc", "40")
	if p := nextPatch(t, ch); p["update_download_percent"] != 40 {
		t.Fatalf("download progress should pass through while an update is available, got %v", p)
	}

	// While installing TeslaMate reports the "updating" state.
	h.HandleMessage("teslamate/cars/1/update_available", "false")
	nextPatch(t, ch)
	h.HandleMessage("teslamate/cars/1/state", "updating")
	h.HandleMessage("teslamate/cars/1/install_perc", "1")
	if p := nextPatch(t, ch); p["update_download_percent"] != 40 {
		t.Fatalf("updating state should re-enable progress, got %v", p)
	}
	if p := nextPatch(t, ch); p["update_install_percent"] != 1 {
		t.Fatalf("install progress should pass through while updating, got %v", p)
	}

	// Install finished: the car comes back online with a new version; the stale percent stays.
	h.HandleMessage("teslamate/cars/1/state", "online")
	p := nextPatch(t, ch)
	if v, ok := p["update_install_percent"]; !ok || v != nil {
		t.Fatalf("finishing the update should clear install progress, got %v", p)
	}
	if v, ok := p["update_download_percent"]; !ok || v != nil {
		t.Fatalf("finishing the update should clear download progress, got %v", p)
	}
	snap, _ := h.Snapshot(1)
	if snap["update_install_percent"] != nil {
		t.Fatalf("snapshot still shows install progress: %v", snap["update_install_percent"])
	}
}
