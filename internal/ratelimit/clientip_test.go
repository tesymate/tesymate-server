package ratelimit

import (
	"net/http/httptest"
	"testing"
)

func TestClientAddr(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8", "127.0.0.1", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name        string
		proxies     TrustedProxies
		remote      string
		xff, realIP string
		want        string
		wantIgnored bool
	}{
		{"direct client", trusted, "203.0.113.7:5000", "", "", "203.0.113.7", false},
		{"no proxies configured: header ignored", nil, "10.0.0.2:5000", "198.51.100.1", "", "10.0.0.2", true},
		{"spoofed header from untrusted peer", trusted, "203.0.113.7:5000", "198.51.100.1", "198.51.100.2", "203.0.113.7", true},
		{"trusted proxy", trusted, "127.0.0.1:5000", "198.51.100.1", "", "198.51.100.1", false},
		{"client-forged entries left of the real one", trusted, "127.0.0.1:5000", "1.2.3.4, 198.51.100.1", "", "198.51.100.1", false},
		{"chain of trusted proxies", trusted, "127.0.0.1:5000", "198.51.100.1, 10.1.1.1", "", "198.51.100.1", false},
		{"only proxies in the chain", trusted, "127.0.0.1:5000", "10.1.1.1", "", "127.0.0.1", false},
		{"garbage hop stops the walk", trusted, "127.0.0.1:5000", "198.51.100.1, nonsense", "", "127.0.0.1", false},
		{"X-Real-IP from trusted proxy", trusted, "10.0.0.5:5000", "", "198.51.100.9", "198.51.100.9", false},
		{"IPv6 proxy and client", trusted, "[fd00::1]:5000", "2001:db8::1", "", "2001:db8::1", false},
		{"IPv4-mapped peer", trusted, "[::ffff:127.0.0.1]:5000", "198.51.100.1", "", "198.51.100.1", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/v1/me", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if tc.realIP != "" {
				r.Header.Set("X-Real-IP", tc.realIP)
			}
			got, ignored := tc.proxies.ClientAddr(r)
			if got.String() != tc.want || ignored != tc.wantIgnored {
				t.Errorf("ClientAddr = %s ignored=%v, want %s ignored=%v", got, ignored, tc.want, tc.wantIgnored)
			}
		})
	}
}

func TestParseTrustedProxiesRejectsGarbage(t *testing.T) {
	if _, err := ParseTrustedProxies([]string{"10.0.0.0/8", "proxy.local"}); err == nil {
		t.Fatal("want an error for a host name")
	}
}
