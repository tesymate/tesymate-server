package store

import (
	"testing"
	"time"
)

func TestCursorRoundTrip(t *testing.T) {
	c := Cursor{T: time.Date(2026, 5, 1, 10, 30, 0, 123000, time.UTC), ID: 4242}
	s := c.Encode()
	got, err := DecodeCursor(&s)
	if err != nil {
		t.Fatal(err)
	}
	if !got.T.Equal(c.T) || got.ID != c.ID {
		t.Fatalf("got %+v want %+v", got, c)
	}
	for _, bad := range []string{"!!", "bm90LWEtY3Vyc29y", "MTox"[:2]} {
		if _, err := DecodeCursor(&bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestNewRange(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.FixedZone("TRT", 3*3600))
	r, err := NewRange(nil, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.To.Location() != time.UTC || r.To.Sub(r.From) != 30*24*time.Hour {
		t.Fatalf("unexpected default range %+v", r)
	}
	from := now.Add(time.Hour)
	if _, err := NewRange(&from, &now, now); err != ErrBadRange {
		t.Fatalf("got %v want ErrBadRange", err)
	}
}

func TestCompatibility(t *testing.T) {
	cases := map[int64]string{
		20240101000000:      "unsupported_older",
		MinSchemaVersion:    "supported",
		MaxTestedSchemaVers: "supported",
		20270101000000:      "untested_newer",
	}
	for v, want := range cases {
		if got := Compatibility(v); got != want {
			t.Errorf("%d: got %s want %s", v, got, want)
		}
	}
}

func TestDailyRange(t *testing.T) {
	ist, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 16, 22, 30, 0, 0, time.UTC) // 01:30 on Nov 17 in Istanbul
	r, err := DailyRange(nil, nil, ist, now, BucketDay)
	if err != nil {
		t.Fatal(err)
	}
	wantTo := time.Date(2026, 11, 18, 0, 0, 0, 0, ist).UTC()
	if !r.To.Equal(wantTo) || r.To.Sub(r.From) != 30*24*time.Hour {
		t.Fatalf("got %v – %v, want to=%v", r.From, r.To, wantTo)
	}
	from := now.AddDate(-2, 0, 0)
	if _, err := DailyRange(&from, &now, ist, now, BucketDay); err != ErrRangeTooLong {
		t.Fatalf("got %v, want ErrRangeTooLong", err)
	}
	// Months allow multi-year custom ranges, up to about ten years.
	if _, err := DailyRange(&from, &now, ist, now, BucketMonth); err != nil {
		t.Fatalf("two years by month: %v", err)
	}
	long := now.AddDate(-11, 0, 0)
	if _, err := DailyRange(&long, &now, ist, now, BucketMonth); err != ErrMonthRangeTooLong {
		t.Fatalf("got %v, want ErrMonthRangeTooLong", err)
	}
}

func TestParseBucket(t *testing.T) {
	for in, want := range map[string]string{"": BucketDay, "day": BucketDay, "month": BucketMonth} {
		got, err := ParseBucket(&in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	if got, err := ParseBucket(nil); got != BucketDay || err != nil {
		t.Errorf("nil: got %q, %v", got, err)
	}
	bad := "week"
	if _, err := ParseBucket(&bad); err != ErrBadBucket {
		t.Errorf("week: got %v", err)
	}
}

func TestRangeBounds(t *testing.T) {
	ist := time.FixedZone("TRT", 3*3600)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, ist)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, ist)
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, ist)

	// Offsets are kept as instants: local midnight in Istanbul is 21:00 UTC the day before.
	r, err := OpenRange(&from, &to)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 31, 21, 0, 0, 0, time.UTC); !r.From.Equal(want) || r.From.Location() != time.UTC {
		t.Errorf("from = %v, want %v in UTC", r.From, want)
	}

	// Without bounds a list is unbounded.
	if r, err := OpenRange(nil, nil); err != nil || r.From.Year() != 1970 || r.To.Year() != 9999 {
		t.Errorf("open range: %+v %v", r, err)
	}

	old := time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC)
	far := time.Date(2100, 1, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		from, to *time.Time
		want     error
	}{
		{"from before 1970", &old, &to, ErrBadBound},
		{"to after 2100", &from, &far, ErrBadBound},
		{"from equals to", &from, &from, ErrBadRange},
		{"reversed", &to, &from, ErrBadRange},
		{"only to before 1970", nil, &old, ErrBadBound},
	}
	for _, tc := range cases {
		if _, err := OpenRange(tc.from, tc.to); err != tc.want {
			t.Errorf("OpenRange %s: got %v, want %v", tc.name, err, tc.want)
		}
		if _, err := NewRange(tc.from, tc.to, now); err != tc.want {
			t.Errorf("NewRange %s: got %v, want %v", tc.name, err, tc.want)
		}
		if _, err := DailyRange(tc.from, tc.to, ist, now, BucketDay); err != tc.want {
			t.Errorf("DailyRange %s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}
