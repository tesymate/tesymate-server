package ratelimit

import (
	"fmt"
	"net/netip"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) add(d time.Duration)     { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)} }
func testGuard(c *clock, max int) *Guard { g := NewGuard(cfg(max)); g.now = c.now; return g }

func cfg(max int) GuardConfig {
	return GuardConfig{Limit: 3, Window: 10 * time.Minute, Block: 15 * time.Minute, MaxBlock: time.Hour, MaxEntries: max}
}

func TestGuardBlocksAfterLimit(t *testing.T) {
	c := newClock()
	g := testGuard(c, 0)
	for i := range 2 {
		if _, blocked := g.Fail("a"); blocked {
			t.Fatalf("blocked after %d failures", i+1)
		}
	}
	if _, blocked := g.Blocked("a"); blocked {
		t.Fatal("blocked before the limit")
	}
	d, blocked := g.Fail("a")
	if !blocked || d != 15*time.Minute {
		t.Fatalf("third failure: blocked=%v d=%v, want a 15m block", blocked, d)
	}
	if left, ok := g.Blocked("a"); !ok || left != 15*time.Minute {
		t.Fatalf("Blocked = %v %v", left, ok)
	}
	if _, ok := g.Blocked("b"); ok {
		t.Fatal("another client is blocked too")
	}
	c.add(15*time.Minute + time.Second)
	if _, ok := g.Blocked("a"); ok {
		t.Fatal("still blocked after the block ended")
	}
}

func TestGuardWindowForgetsOldFailures(t *testing.T) {
	c := newClock()
	g := testGuard(c, 0)
	g.Fail("a")
	g.Fail("a")
	c.add(11 * time.Minute)
	if _, blocked := g.Fail("a"); blocked {
		t.Fatal("failures outside the window counted")
	}
}

func TestGuardBackoff(t *testing.T) {
	c := newClock()
	g := testGuard(c, 0)
	want := []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour} // capped at MaxBlock
	for i, w := range want {
		var d time.Duration
		for range 3 {
			d, _ = g.Fail("a")
		}
		if d != w {
			t.Fatalf("block %d = %v, want %v", i+1, d, w)
		}
		c.add(d + time.Second)
	}
	// A long quiet period resets the backoff.
	c.add(2 * time.Hour)
	var d time.Duration
	for range 3 {
		d, _ = g.Fail("a")
	}
	if d != 15*time.Minute {
		t.Fatalf("after a quiet period block = %v, want the base 15m", d)
	}
}

func TestGuardMemoryBound(t *testing.T) {
	c := newClock()
	g := testGuard(c, 100)
	// Block one client, then flood with single failures from many others.
	for range 3 {
		g.Fail("attacker")
	}
	for i := range 10_000 {
		g.Fail(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	if n := g.Len(); n > 100 {
		t.Fatalf("Len = %d, want at most 100", n)
	}
	if _, ok := g.Blocked("attacker"); !ok {
		t.Fatal("a blocked client was evicted while unblocked ones were available")
	}
	// The periodic sweep drops entries that carry no information any more. The attacker's
	// strike is remembered for MaxBlock after its block ends, so the backoff still applies.
	c.add(time.Hour + 2*time.Minute)
	g.Fail("late")
	if _, ok := g.m["attacker"]; !ok {
		t.Fatal("the attacker's strike was forgotten before MaxBlock passed")
	}
	c.add(time.Hour)
	g.Fail("later")
	if n := g.Len(); n != 1 { // only "later"; the attacker and "late" have nothing left to remember
		t.Fatalf("after sweep Len = %d, want 1", n)
	}
}

func TestBuckets(t *testing.T) {
	c := newClock()
	b := NewBuckets(2, 5, 0)
	b.now = c.now
	for i := range 5 {
		if ok, _ := b.Allow("k"); !ok {
			t.Fatalf("request %d of the burst refused", i+1)
		}
	}
	ok, wait := b.Allow("k")
	if ok || wait != 500*time.Millisecond {
		t.Fatalf("over burst: ok=%v wait=%v, want refused with 500ms", ok, wait)
	}
	if ok, _ := b.Allow("other"); !ok {
		t.Fatal("keys share a bucket")
	}
	c.add(time.Second) // refills two tokens
	for range 2 {
		if ok, _ := b.Allow("k"); !ok {
			t.Fatal("refill did not happen")
		}
	}
	if ok, _ := b.Allow("k"); ok {
		t.Fatal("refilled more than the rate")
	}
}

func TestBucketsMemoryBound(t *testing.T) {
	c := newClock()
	b := NewBuckets(1, 10, 50)
	b.now = c.now
	for i := range 5000 {
		b.Allow(fmt.Sprint(i))
	}
	if n := b.Len(); n > 50 {
		t.Fatalf("Len = %d, want at most 50", n)
	}
	c.add(time.Minute + time.Second) // every bucket refills
	b.Allow("x")
	if n := b.Len(); n != 1 {
		t.Fatalf("after sweep Len = %d, want 1", n)
	}
}

func TestClientKey(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":             "203.0.113.7",
		"::ffff:203.0.113.7":      "203.0.113.7",
		"2001:db8:1:2:3:4:5:6":    "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1234": "2001:db8:1:2::/64",
	} {
		if got := ClientKey(netip.MustParseAddr(in)); got != want {
			t.Errorf("ClientKey(%s) = %s, want %s", in, got, want)
		}
	}
}
