package datastatus

import (
	"testing"
	"time"
)

var now = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) *time.Time { t := now.Add(-d); return &t }

func bptr(b bool) *bool { return &b }

const h = time.Hour

func TestEvaluate(t *testing.T) {
	cases := []struct {
		name   string
		in     Inputs
		stale  bool
		reason string
		since  *time.Time
	}{
		{
			name: "recent position is fresh whatever else says",
			in:   Inputs{LastPosition: ago(2 * h), TokensKnown: true},
		},
		{
			name: "recent state change is fresh",
			in:   Inputs{LastPosition: ago(72 * h), State: "asleep", StateStart: ago(3 * h)},
		},
		{
			name: "car asleep for days with heartbeat and fresh token is fresh",
			in: Inputs{LastPosition: ago(120 * h), State: "asleep", StateStart: ago(119 * h),
				Heartbeat: *ago(time.Minute), HeartbeatKnown: true, Healthy: bptr(true),
				TokensKnown: true, TokensUpdatedAt: ago(4 * h)},
		},
		{
			name: "car asleep for days with only a fresh token (MQTT off) is fresh",
			in: Inputs{LastPosition: ago(120 * h), State: "asleep", StateStart: ago(119 * h),
				TokensKnown: true, TokensUpdatedAt: ago(5 * h)},
		},
		{
			name: "car asleep with no readable signal is fresh (no false alarms)",
			in:   Inputs{LastPosition: ago(120 * h), State: "asleep", StateStart: ago(119 * h)},
		},
		{
			name: "old TeslaMate without heartbeat while asleep is fresh",
			in: Inputs{LastPosition: ago(120 * h), State: "asleep", StateStart: ago(119 * h),
				Heartbeat: *ago(119 * h), HeartbeatKnown: true},
		},
		{
			name: "tokens row missing means signed out",
			in: Inputs{LastPosition: ago(30 * h), State: "asleep", StateStart: ago(29 * h),
				Heartbeat: *ago(time.Minute), HeartbeatKnown: true, TokensKnown: true},
			stale: true, reason: ReasonSignedOut, since: ago(29 * h),
		},
		{
			name: "token stale but TeslaMate publishing means auth failed",
			in: Inputs{LastPosition: ago(40 * h), State: "asleep", StateStart: ago(39 * h),
				Heartbeat: *ago(time.Minute), HeartbeatKnown: true, Healthy: bptr(true),
				TokensKnown: true, TokensUpdatedAt: ago(30 * h)},
			stale: true, reason: ReasonAuthFailed, since: ago(30 * h),
		},
		{
			name: "token and heartbeat stale means TeslaMate not running",
			in: Inputs{LastPosition: ago(100 * h), State: "asleep", StateStart: ago(99 * h),
				Heartbeat: *ago(26 * h), HeartbeatKnown: true,
				TokensKnown: true, TokensUpdatedAt: ago(28 * h)},
			stale: true, reason: ReasonNotRunning, since: ago(26 * h),
		},
		{
			name: "token stale and MQTT off means TeslaMate not running",
			in: Inputs{LastPosition: ago(100 * h), State: "online", StateStart: ago(99 * h),
				TokensKnown: true, TokensUpdatedAt: ago(25 * h)},
			stale: true, reason: ReasonNotRunning, since: ago(25 * h),
		},
		{
			name: "short threshold does not flag a token that is not due yet",
			in: Inputs{Threshold: 2 * h, LastPosition: ago(10 * h), State: "asleep", StateStart: ago(9 * h),
				TokensKnown: true, TokensUpdatedAt: ago(5 * h)},
		},
		{
			name: "healthy false with heartbeat means unhealthy",
			in: Inputs{LastPosition: ago(30 * h), State: "asleep", StateStart: ago(29 * h),
				Heartbeat: *ago(time.Minute), HeartbeatKnown: true, Healthy: bptr(false),
				TokensKnown: true, TokensUpdatedAt: ago(3 * h)},
			stale: true, reason: ReasonUnhealthy, since: ago(29 * h),
		},
		{
			name: "stale healthy false without heartbeat is ignored",
			in: Inputs{LastPosition: ago(30 * h), State: "asleep", StateStart: ago(29 * h),
				Heartbeat: *ago(28 * h), HeartbeatKnown: true, Healthy: bptr(false),
				TokensKnown: true, TokensUpdatedAt: ago(3 * h)},
		},
		{
			name: "car offline with TeslaMate alive means car offline",
			in: Inputs{LastPosition: ago(50 * h), State: "offline", StateStart: ago(48 * h),
				Heartbeat: *ago(time.Minute), HeartbeatKnown: true, Healthy: bptr(true),
				TokensKnown: true, TokensUpdatedAt: ago(1 * h)},
			stale: true, reason: ReasonOffline, since: ago(48 * h),
		},
		{
			name: "car online but nothing recorded is unknown",
			in: Inputs{LastPosition: ago(30 * h), State: "online", StateStart: ago(31 * h),
				Heartbeat: *ago(time.Minute), HeartbeatKnown: true,
				TokensKnown: true, TokensUpdatedAt: ago(1 * h)},
			stale: true, reason: ReasonUnknown, since: ago(30 * h),
		},
		{
			name: "no token access and heartbeat stopped while online means not running",
			in: Inputs{LastPosition: ago(30 * h), State: "online", StateStart: ago(31 * h),
				Heartbeat: *ago(27 * h), HeartbeatKnown: true},
			stale: true, reason: ReasonNotRunning, since: ago(27 * h),
		},
		{
			name: "closed state row end counts as data",
			in:   Inputs{LastPosition: ago(50 * h), State: "online", StateStart: ago(49 * h), StateEnd: ago(1 * h)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.Now = now
			got := Evaluate(c.in)
			if got.Stale != c.stale || got.Reason != c.reason {
				t.Fatalf("got stale=%v reason=%q, want stale=%v reason=%q", got.Stale, got.Reason, c.stale, c.reason)
			}
			if c.since != nil && (got.Since == nil || !got.Since.Equal(*c.since)) {
				t.Fatalf("since = %v, want %v", got.Since, *c.since)
			}
			if !c.stale && got.Since != nil {
				t.Fatalf("since set on fresh data: %v", got.Since)
			}
		})
	}
}

func TestEvaluateDefaultsAndTimes(t *testing.T) {
	got := Evaluate(Inputs{Now: now, LastPosition: ago(3 * h), StateStart: ago(5 * h),
		Heartbeat: *ago(time.Minute), TokensUpdatedAt: ago(2 * h)})
	if got.Threshold != DefaultThreshold {
		t.Fatalf("threshold = %v", got.Threshold)
	}
	if !got.LastDataAt.Equal(*ago(3 * h)) {
		t.Fatalf("last data = %v", got.LastDataAt)
	}
	if !got.TeslaMateSeenAt.Equal(*ago(time.Minute)) {
		t.Fatalf("seen = %v", got.TeslaMateSeenAt)
	}
}

func TestTeslaAuth(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		known bool
		at    *time.Time
		want  string
	}{
		{false, nil, ""},
		{false, &now, ""},
		{true, nil, TeslaSignedOut},
		{true, &now, TeslaSignedIn},
	} {
		if got := TeslaAuth(c.known, c.at); got != c.want {
			t.Errorf("TeslaAuth(%v, %v) = %q, want %q", c.known, c.at, got, c.want)
		}
	}
}
