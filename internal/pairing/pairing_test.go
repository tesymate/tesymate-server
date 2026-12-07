package pairing

import (
	"bytes"
	"net/url"
	"testing"
)

func TestLink(t *testing.T) {
	link, err := Link(" https://tm.example.com/ ", "tsm_abc+/=")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "tesymate" || u.Host != "connect" {
		t.Fatalf("unexpected link %s", link)
	}
	if got := u.Query().Get("url"); got != "https://tm.example.com" {
		t.Errorf("url = %q", got)
	}
	if got := u.Query().Get("key"); got != "tsm_abc+/=" {
		t.Errorf("key = %q (must survive query encoding)", got)
	}
	for _, bad := range []string{"", "tm.example.com", "ftp://x", "https://"} {
		if _, err := Link(bad, "k"); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestWriteQR(t *testing.T) {
	var b bytes.Buffer
	WriteQR(&b, "tesymate://connect?url=https%3A%2F%2Fx&key=tsm_x")
	if b.Len() < 100 {
		t.Fatalf("QR output too short: %d bytes", b.Len())
	}
}
