package store

import (
	"testing"
	"time"
)

func TestTireBucket(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		days float64
		want string
	}{{1, BucketHour}, {7, BucketHour}, {8, BucketHour}, {8.5, BucketDay}, {30, BucketDay}, {366, BucketDay}} {
		r := Range{From: at, To: at.Add(time.Duration(c.days * 24 * float64(time.Hour)))}
		if got := TireBucket(r); got != c.want {
			t.Errorf("TireBucket(%v days) = %s, want %s", c.days, got, c.want)
		}
	}
}
