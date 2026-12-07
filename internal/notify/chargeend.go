package notify

import (
	"context"
	"math"
	"time"
)

// ChargeSession is the TeslaMate charging process behind a charge-end event.
type ChargeSession struct {
	ID         int64
	Start      time.Time
	End        *time.Time // nil while TeslaMate has not closed the process yet
	StartLevel *int
	AddedKwh   *float64
	UsedKwh    *float64 // set when TeslaMate closes the process
}

// Waiting for TeslaMate to close the charging process: the live state reports the end first,
// and TeslaMate writes the end time and the energy used shortly after. After the last try the
// message goes out with what is known (the process id and its start).
const (
	chargeSessionTries = 8
	chargeSessionWait  = 15 * time.Second
)

// isChargeEnd reports the types that end a charging session.
func isChargeEnd(typ string) bool {
	return typ == TypeChargeFinished || typ == TypeChargeLimitReached || typ == TypeChargeInterrupted
}

// dispatchChargeEnd adds the charging process to a charge-end event and delivers it.
// It runs on its own goroutine: it may wait for TeslaMate for up to two minutes.
func (e *Engine) dispatchChargeEnd(ctx context.Context, ev Event, loc *time.Location) {
	wait := e.ChargeSessionWait
	if wait <= 0 {
		wait = chargeSessionWait
	}
	var s ChargeSession
	found := false
	for try := 0; try < chargeSessionTries; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		cs, ok, err := e.ChargeSession(ctx, ev.CarID, ev.Time)
		if err != nil {
			e.Log.Warn("notifications: reading the charge", "err", err)
			continue
		}
		if ok {
			s, found = cs, true
			if cs.End != nil {
				break
			}
		}
	}
	if found {
		ev.Data = chargeEndData(ev.Data, s, ev.Time, loc)
	}
	e.Dispatch(ctx, ev)
}

// chargeEndData adds the charging process to an event's data: charge_id (for the app to open
// the charge), when it started and ended, how long it took, energy added and used, efficiency.
// Clock times are in the owner's time zone, like daily_summary. Every key is optional for the
// receiver: older servers send none of them.
func chargeEndData(d map[string]any, s ChargeSession, at time.Time, loc *time.Location) map[string]any {
	out := make(map[string]any, len(d)+10)
	for k, v := range d {
		out[k] = v
	}
	end := at
	if s.End != nil {
		end = *s.End
	}
	clock := func(t time.Time) string { return t.In(loc).Format("15:04") }
	out["charge_id"] = s.ID
	out["started_at"] = s.Start.Unix()
	out["ended_at"] = end.Unix()
	out["started_clock"] = clock(s.Start)
	out["ended_clock"] = clock(end)
	if m := int(end.Sub(s.Start).Minutes()); m >= 0 {
		out["duration_minutes"] = m
	}
	if s.StartLevel != nil {
		out["start_battery_level"] = *s.StartLevel
	}
	if s.AddedKwh != nil && *s.AddedKwh > 0 {
		out["charge_energy_added_kwh"] = *s.AddedKwh
	}
	if s.UsedKwh != nil && *s.UsedKwh > 0 {
		out["charge_energy_used_kwh"] = *s.UsedKwh
		if added, ok := num(out["charge_energy_added_kwh"]); ok && added > 0 {
			// The same rule as the app's charge screen: added over used, at most 100 %.
			out["efficiency_percent"] = int(math.Round(math.Min(1, added / *s.UsedKwh) * 100))
		}
	}
	return out
}
