package store

import (
	"slices"
	"testing"
	"time"
)

func TestTimelineCursorRoundTrip(t *testing.T) {
	c := TimelineCursor{T: time.Date(2026, 11, 16, 13, 23, 4, 123456000, time.UTC), Rank: 2, ID: 2181}
	enc := c.Encode()
	got, err := DecodeTimelineCursor(&enc)
	if err != nil || *got != c {
		t.Fatalf("round trip: got %+v, %v", got, err)
	}
	for _, bad := range []string{"!!", "MTIz", Cursor{T: c.T, ID: 1}.Encode()} {
		if _, err := DecodeTimelineCursor(&bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
	if c, err := DecodeTimelineCursor(nil); c != nil || err != nil {
		t.Errorf("nil cursor: %v %v", c, err)
	}
}

func TestParseKinds(t *testing.T) {
	s := "drive, parked,drive"
	got, err := ParseKinds(&s)
	if err != nil || !slices.Equal(got, []string{"drive", "parked"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	bad := "drive,flying"
	if _, err := ParseKinds(&bad); err == nil {
		t.Error("unknown kind must fail")
	}
	if got, _ := ParseKinds(nil); got != nil {
		t.Errorf("nil means all, got %v", got)
	}
}
