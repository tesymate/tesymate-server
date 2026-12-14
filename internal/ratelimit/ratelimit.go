// Package ratelimit protects the API from key guessing and request floods.
//
// Two independent mechanisms, both in memory (the server is a single process):
//
//   - Guard counts authentication failures per client. After Limit failures within Window the
//     client is blocked for Block; each further block doubles the time up to MaxBlock. While a
//     client is blocked, its requests are rejected before any key lookup.
//   - Buckets is a token bucket limiter keyed by client or by API key.
//
// Both keep at most a fixed number of entries and drop stale ones at most once a minute while
// they are written to, so memory stays bounded without a background goroutine.
package ratelimit

import (
	"math"
	"net/netip"
	"sync"
	"time"
)

// DefaultMaxEntries bounds each table. One entry is well under 100 bytes.
const DefaultMaxEntries = 10_000

const sweepEvery = time.Minute

// ClientKey groups addresses that belong to one client: the IPv4 address itself, or the /64
// prefix of an IPv6 address (one home connection usually owns a whole /64, so an attacker could
// otherwise rotate addresses within it).
func ClientKey(a netip.Addr) string {
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// GuardConfig sets the failure thresholds.
type GuardConfig struct {
	Limit      int           // failures that trigger a block
	Window     time.Duration // failures older than this are forgotten
	Block      time.Duration // first block
	MaxBlock   time.Duration // cap for the doubling
	MaxEntries int           // 0 means DefaultMaxEntries
}

type failState struct {
	count       int
	windowStart time.Time
	blockedTill time.Time
	strikes     int // blocks so far; reset after MaxBlock without a new block
}

// Guard tracks authentication failures per client.
type Guard struct {
	cfg       GuardConfig
	now       func() time.Time
	mu        sync.Mutex
	m         map[string]*failState
	lastSweep time.Time
}

func NewGuard(cfg GuardConfig) *Guard {
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = DefaultMaxEntries
	}
	return &Guard{cfg: cfg, now: time.Now, m: map[string]*failState{}}
}

// Blocked reports whether the client is blocked and for how long.
func (g *Guard) Blocked(client string) (time.Duration, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.m[client]
	if st == nil {
		return 0, false
	}
	if left := st.blockedTill.Sub(g.now()); left > 0 {
		return left, true
	}
	return 0, false
}

// Fail records a failed authentication. When it starts a block, it returns the block duration
// and true, so the caller can log it once.
func (g *Guard) Fail(client string) (time.Duration, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.sweepLocked(now)
	st := g.m[client]
	if st == nil {
		g.makeRoomLocked(now)
		st = &failState{}
		g.m[client] = st
	}
	if now.Before(st.blockedTill) {
		return 0, false // already blocked; Blocked() normally stops requests before this point
	}
	if st.strikes > 0 && now.Sub(st.blockedTill) > g.cfg.MaxBlock {
		st.strikes = 0 // behaved for a long time: start over at the base block
	}
	if st.count == 0 || now.Sub(st.windowStart) > g.cfg.Window {
		st.count, st.windowStart = 0, now
	}
	st.count++
	if st.count < g.cfg.Limit {
		return 0, false
	}
	d := g.blockFor(st.strikes)
	st.strikes++
	st.count = 0
	st.blockedTill = now.Add(d)
	return d, true
}

func (g *Guard) blockFor(strikes int) time.Duration {
	d := g.cfg.Block
	for range strikes {
		if d >= g.cfg.MaxBlock/2 {
			return g.cfg.MaxBlock
		}
		d *= 2
	}
	return min(d, g.cfg.MaxBlock)
}

// idle reports whether an entry carries no information any more.
func (g *Guard) idle(st *failState, now time.Time) bool {
	if now.Before(st.blockedTill) {
		return false
	}
	if st.count > 0 && now.Sub(st.windowStart) <= g.cfg.Window {
		return false
	}
	return st.strikes == 0 || now.Sub(st.blockedTill) > g.cfg.MaxBlock
}

func (g *Guard) sweepLocked(now time.Time) {
	if now.Sub(g.lastSweep) < sweepEvery {
		return
	}
	g.lastSweep = now
	for k, st := range g.m {
		if g.idle(st, now) {
			delete(g.m, k)
		}
	}
}

// makeRoomLocked frees one slot when the table is full: an idle entry, else one that is not
// blocked, else any. Blocked clients are kept as long as possible.
func (g *Guard) makeRoomLocked(now time.Time) {
	if len(g.m) < g.cfg.MaxEntries {
		return
	}
	var notBlocked, any string
	for k, st := range g.m {
		if g.idle(st, now) {
			delete(g.m, k)
			return
		}
		if notBlocked == "" && !now.Before(st.blockedTill) {
			notBlocked = k
		}
		if any == "" {
			any = k
		}
	}
	if notBlocked != "" {
		delete(g.m, notBlocked)
	} else {
		delete(g.m, any)
	}
}

// Len returns the number of tracked clients (for tests and diagnostics).
func (g *Guard) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.m)
}

type bucket struct {
	tokens float64
	last   time.Time
}

// Buckets is a token bucket limiter: each key may send Burst requests at once and Rate
// requests per second on average.
type Buckets struct {
	rate       float64
	burst      float64
	maxEntries int
	now        func() time.Time
	mu         sync.Mutex
	m          map[string]*bucket
	lastSweep  time.Time
}

func NewBuckets(rate float64, burst, maxEntries int) *Buckets {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntries
	}
	return &Buckets{rate: rate, burst: float64(max(burst, 1)), maxEntries: maxEntries,
		now: time.Now, m: map[string]*bucket{}}
}

// Allow takes one token for key. When none is left it returns false and how long until one is.
func (b *Buckets) Allow(key string) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.sweepLocked(now)
	bk := b.m[key]
	if bk == nil {
		b.makeRoomLocked(now)
		bk = &bucket{tokens: b.burst, last: now}
		b.m[key] = bk
	} else {
		bk.tokens = math.Min(b.burst, bk.tokens+now.Sub(bk.last).Seconds()*b.rate)
		bk.last = now
	}
	if bk.tokens >= 1 {
		bk.tokens--
		return true, 0
	}
	wait := time.Duration((1 - bk.tokens) / b.rate * float64(time.Second))
	return false, wait
}

// full reports whether a bucket has refilled, which makes it the same as a missing one.
func (b *Buckets) full(bk *bucket, now time.Time) bool {
	return bk.tokens+now.Sub(bk.last).Seconds()*b.rate >= b.burst
}

func (b *Buckets) sweepLocked(now time.Time) {
	if now.Sub(b.lastSweep) < sweepEvery {
		return
	}
	b.lastSweep = now
	for k, bk := range b.m {
		if b.full(bk, now) {
			delete(b.m, k)
		}
	}
}

// makeRoomLocked frees one slot when the table is full, preferring a refilled bucket. Dropping
// a partly drained bucket only gives that key a fresh burst, which errs on the side of the user.
func (b *Buckets) makeRoomLocked(now time.Time) {
	if len(b.m) < b.maxEntries {
		return
	}
	var any string
	for k, bk := range b.m {
		if b.full(bk, now) {
			delete(b.m, k)
			return
		}
		if any == "" {
			any = k
		}
	}
	delete(b.m, any)
}

// Len returns the number of tracked keys (for tests and diagnostics).
func (b *Buckets) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.m)
}
