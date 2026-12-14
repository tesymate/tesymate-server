// Package datastatus decides whether TeslaMate has stopped recording data for a car.
//
// The rule (also in docs/api.md, "Data status"):
//
//  1. Data is fresh when TeslaMate recorded a position or a state change within the threshold
//     (default 24 hours). Nothing else is checked.
//  2. Otherwise the gap is explained by the signals that show TeslaMate itself is alive:
//     - the heartbeat: TeslaMate 2.1+ publishes the MQTT topic `healthy` unretained on every
//     poll, about every 30 seconds, even while the car sleeps;
//     - the token: TeslaMate refreshes its Tesla token about every 6 hours and saves it with a
//     new `updated_at` in `private.tokens`; signing out deletes the row.
//  3. In order, the first match wins:
//     - tokens row missing                                → teslamate_signed_out
//     - token not refreshed for max(threshold, 12 h), heartbeat recent → tesla_auth_failed
//     - token not refreshed and no recent heartbeat        → teslamate_not_running
//     - heartbeat recent and `healthy` false               → teslamate_unhealthy
//     - car asleep                                         → fresh (a parked car may sleep for days)
//     - car offline                                        → car_offline
//     - no token info and the heartbeat stopped            → teslamate_not_running
//     - anything else                                      → unknown
//
// A signal that cannot be read (MQTT off, TeslaMate older than 2.1, no access to
// `private.tokens`) never makes data stale on its own: a sleeping car with no readable signal
// counts as fresh, so the warning has no false alarms at the cost of missing some outages.
package datastatus

import "time"

// Reasons. The list is open: clients treat unknown values like Unknown.
const (
	ReasonSignedOut  = "teslamate_signed_out"
	ReasonAuthFailed = "tesla_auth_failed"
	ReasonNotRunning = "teslamate_not_running"
	ReasonUnhealthy  = "teslamate_unhealthy"
	ReasonOffline    = "car_offline"
	ReasonUnknown    = "unknown"
)

const (
	DefaultThreshold = 24 * time.Hour
	// minTokenWindow covers TeslaMate's refresh cadence (75% of an 8 hour token) with margin,
	// so a short threshold does not flag a token that is simply not due yet.
	minTokenWindow = 12 * time.Hour
)

// Inputs are the signals for one car. Nil or zero times are unknown.
type Inputs struct {
	Now       time.Time
	Threshold time.Duration

	LastPosition *time.Time
	State        string // newest states row: online, asleep, offline (or empty)
	StateStart   *time.Time
	StateEnd     *time.Time

	// Heartbeat is the last live MQTT message for the car (zero if none since start).
	Heartbeat time.Time
	// HeartbeatKnown is true when the MQTT subscriber runs.
	HeartbeatKnown bool
	Healthy        *bool

	TokensKnown     bool
	TokensUpdatedAt *time.Time
}

// Status is the outcome for one car.
type Status struct {
	LastDataAt      *time.Time
	TeslaMateSeenAt *time.Time
	Stale           bool
	Reason          string // empty when not stale
	Since           *time.Time
	Threshold       time.Duration
}

// Evaluate applies the rule in the package comment.
func Evaluate(in Inputs) Status {
	if in.Threshold <= 0 {
		in.Threshold = DefaultThreshold
	}
	recent := func(t *time.Time, window time.Duration) bool {
		return t != nil && in.Now.Sub(*t) < window
	}

	var hb *time.Time
	if !in.Heartbeat.IsZero() {
		h := in.Heartbeat
		hb = &h
	}
	out := Status{
		LastDataAt:      latest(in.LastPosition, in.StateStart, in.StateEnd),
		TeslaMateSeenAt: latest(hb, in.TokensUpdatedAt),
		Threshold:       in.Threshold,
	}
	if recent(out.LastDataAt, in.Threshold) {
		return out
	}

	alive := recent(hb, in.Threshold)
	tokenFresh := recent(in.TokensUpdatedAt, max(in.Threshold, minTokenWindow))
	stale := func(reason string, since ...*time.Time) Status {
		out.Stale, out.Reason = true, reason
		out.Since = latest(append(since, out.LastDataAt)...)
		return out
	}

	switch {
	case in.TokensKnown && in.TokensUpdatedAt == nil:
		return stale(ReasonSignedOut)
	case in.TokensKnown && !tokenFresh && alive:
		return stale(ReasonAuthFailed, in.TokensUpdatedAt)
	case in.TokensKnown && !tokenFresh:
		return stale(ReasonNotRunning, hb, in.TokensUpdatedAt)
	case alive && in.Healthy != nil && !*in.Healthy:
		return stale(ReasonUnhealthy)
	case in.State == "asleep":
		return out
	case in.State == "offline":
		return stale(ReasonOffline)
	case !in.TokensKnown && in.HeartbeatKnown && hb != nil && !alive:
		return stale(ReasonNotRunning, hb)
	default:
		return stale(ReasonUnknown)
	}
}

func latest(ts ...*time.Time) *time.Time {
	var out *time.Time
	for _, t := range ts {
		if t != nil && (out == nil || t.After(*out)) {
			out = t
		}
	}
	return out
}

// Values of ServerInfo.teslamate.tesla_auth (feature "tesla_auth"). The list is open.
const (
	TeslaSignedIn  = "signed_in"
	TeslaSignedOut = "signed_out"
)

// TeslaAuth says whether TeslaMate holds Tesla tokens, for the whole server: unlike Evaluate it
// needs no car, so it also explains a TeslaMate that was never signed in and has no cars yet.
// It returns "" when private.tokens cannot be read.
func TeslaAuth(tokensKnown bool, updatedAt *time.Time) string {
	switch {
	case !tokensKnown:
		return ""
	case updatedAt == nil:
		return TeslaSignedOut
	default:
		return TeslaSignedIn
	}
}
