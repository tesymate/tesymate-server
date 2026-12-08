package pairing

import (
	"strings"
	"testing"
)

func TestNewCode(t *testing.T) {
	seen := map[string]bool{}
	for range 2000 {
		c, err := NewCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(c) != codeLen || strings.Trim(c, Alphabet) != "" {
			t.Fatalf("bad code %q", c)
		}
		seen[c] = true
	}
	if len(seen) < 1990 {
		t.Fatalf("only %d distinct codes out of 2000", len(seen))
	}
	if strings.ContainsAny(Alphabet, "IL0O1") {
		t.Fatal("alphabet holds confusable characters")
	}
}

func TestNormalizeCode(t *testing.T) {
	for in, want := range map[string]string{
		"ABCD-2345":      "ABCD2345",
		"abcd-2345":      "ABCD2345",
		" ab cd 2345":    "ABCD2345",
		"ABCD2345":       "ABCD2345",
		"ABCD\u20112345": "ABCD2345", // non-breaking hyphen, as the app displays it
		"ABCD\u20132345": "ABCD2345",
	} {
		got, err := NormalizeCode(in)
		if err != nil || got != want {
			t.Errorf("NormalizeCode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ABCD-234", "ABCD-23456", "ABCD-2340", "ABCI-2345", "ABCD_2345", "ÅBCD-2345"} {
		if _, err := NormalizeCode(in); err == nil {
			t.Errorf("NormalizeCode(%q) accepted", in)
		}
	}
	if got := FormatCode("ABCD2345"); got != "ABCD-2345" {
		t.Errorf("FormatCode = %q", got)
	}
}

func TestCleanDeviceName(t *testing.T) {
	if got := CleanDeviceName("  iPhone\x1b[2J\n "); got != "iPhone[2J" {
		t.Errorf("control characters kept: %q", got)
	}
	long := strings.Repeat("ş", 100)
	if got := CleanDeviceName(long); len([]rune(got)) != MaxDeviceName {
		t.Errorf("not cut to %d characters: %d", MaxDeviceName, len([]rune(got)))
	}
}
