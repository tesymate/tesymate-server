package config

import (
	"slices"
	"testing"
	"time"
)

func TestCORSOrigins(t *testing.T) {
	for in, want := range map[string][]string{
		"*":                                    {"*"},
		"none":                                 nil,
		" None ":                               nil,
		"https://a.example, https://b.example": {"https://a.example", "https://b.example"},
	} {
		if got := corsOrigins(in); !slices.Equal(got, want) {
			t.Errorf("corsOrigins(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCORSDefault(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.CORSOrigins, []string{"*"}) {
		t.Errorf("default CORSOrigins = %v, want [*]", c.CORSOrigins)
	}
}

func TestDataStaleHours(t *testing.T) {
	t.Setenv("DATA_STALE_HOURS", "")
	c, err := Load()
	if err != nil || c.DataStaleAfter != 24*time.Hour {
		t.Fatalf("default = %v, %v", c.DataStaleAfter, err)
	}
	t.Setenv("DATA_STALE_HOURS", "48")
	if c, _ = Load(); c.DataStaleAfter != 48*time.Hour {
		t.Fatalf("48 = %v", c.DataStaleAfter)
	}
	for _, bad := range []string{"0", "x"} {
		t.Setenv("DATA_STALE_HOURS", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestLimits(t *testing.T) {
	for _, k := range []string{"AUTH_FAIL_LIMIT", "AUTH_FAIL_WINDOW", "AUTH_BLOCK_DURATION", "AUTH_BLOCK_MAX",
		"RATE_LIMIT_IP_RPS", "RATE_LIMIT_IP_BURST", "RATE_LIMIT_KEY_RPS", "RATE_LIMIT_KEY_BURST",
		"TRUSTED_PROXIES", "DISABLE_AUTH_BLOCK", "DISABLE_RATE_LIMIT"} {
		t.Setenv(k, "")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.AuthBlockEnabled || !c.RateLimitEnabled || c.AuthFailLimit != 10 || c.AuthFailWindow != 10*time.Minute ||
		c.AuthBlock != 15*time.Minute || c.AuthBlockMax != 24*time.Hour || c.RateLimitIPBurst != 200 ||
		c.RateLimitKeyRate != 10 || len(c.TrustedProxies) != 0 {
		t.Fatalf("defaults: %+v", c)
	}

	t.Setenv("TRUSTED_PROXIES", "172.16.0.0/12, 127.0.0.1")
	t.Setenv("AUTH_BLOCK_DURATION", "1h")
	t.Setenv("DISABLE_RATE_LIMIT", "true")
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	if len(c.TrustedProxies) != 2 || c.AuthBlock != time.Hour || c.RateLimitEnabled {
		t.Fatalf("overrides: %+v", c)
	}

	for k, bad := range map[string]string{"AUTH_FAIL_WINDOW": "10", "AUTH_FAIL_LIMIT": "0",
		"RATE_LIMIT_IP_RPS": "-1", "AUTH_BLOCK_MAX": "30m"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, bad)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%s accepted", k, bad)
			}
		})
	}
}

func TestRelayURL(t *testing.T) {
	t.Setenv("RELAY_URL", "")
	t.Setenv("DISABLE_RELAY", "")
	t.Setenv("DISABLE_NOTIFICATIONS", "")
	c, err := Load()
	if err != nil || c.RelayURL != DefaultRelayURL || !c.Notifications {
		t.Fatalf("default = %q %v %v", c.RelayURL, c.Notifications, err)
	}
	t.Setenv("RELAY_URL", "http://localhost:8080/")
	if c, _ = Load(); c.RelayURL != "http://localhost:8080" {
		t.Errorf("trailing slash kept: %q", c.RelayURL)
	}
	t.Setenv("DISABLE_RELAY", "true")
	if c, _ = Load(); c.RelayURL != "" {
		t.Errorf("DISABLE_RELAY ignored: %q", c.RelayURL)
	}
	t.Setenv("DISABLE_RELAY", "")
	t.Setenv("RELAY_URL", "relay.example")
	if _, err := Load(); err == nil {
		t.Error("URL without scheme accepted")
	}
}
