// Package config loads runtime configuration from environment variables.
//
// Variable names intentionally match TeslaMate's own (DATABASE_*, MQTT_*) so the
// same .env file can be shared in a docker compose stack.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultRelayURL is the relay Tesymate operates.
const DefaultRelayURL = "https://relay.tesymate.com"

type Config struct {
	ListenAddr string
	LogLevel   string
	// CORSOrigins lists browser origins allowed to call the API: ["*"] (default) allows any,
	// an empty list allows none. Native apps are not subject to CORS.
	CORSOrigins []string

	DatabaseURL string

	MQTTEnabled   bool
	MQTTHost      string
	MQTTPort      int
	MQTTUsername  string
	MQTTPassword  string
	MQTTTLS       bool
	MQTTNamespace string

	// PublicURL is how phones reach this server; doctor checks that it answers.
	PublicURL string

	KeyCacheTTL time.Duration

	// Built-in HTTPS (optional; most installs use a reverse proxy or tunnel instead).
	TLSDomains  []string
	TLSEmail    string
	TLSCertFile string
	TLSKeyFile  string
	DataDir     string

	// UpdateCheck looks up the latest Tesymate server and TeslaMate releases on GitHub.
	UpdateCheck bool

	// Notifications runs the event engine and the /v1/notifications endpoints.
	Notifications bool
	// RelayURL is the Tesymate relay for end-to-end encrypted push notifications; empty turns
	// relay notifications off (DISABLE_RELAY). The server contacts it only after a phone pairs.
	RelayURL string

	// DataStaleAfter is how long TeslaMate may record nothing for a car before the API reports
	// its data as stale (CarState.data_status). A sleeping car with a running TeslaMate is
	// never stale; see internal/datastatus.
	DataStaleAfter time.Duration

	// TrustedProxies lists reverse proxies (CIDRs or addresses) whose X-Forwarded-For and
	// X-Real-IP headers name the real client. Empty: the socket address is the client.
	TrustedProxies []string

	// Brute-force protection: AuthFailLimit invalid keys within AuthFailWindow block the client
	// for AuthBlock, doubling on each repeat up to AuthBlockMax.
	AuthBlockEnabled bool
	AuthFailLimit    int
	AuthFailWindow   time.Duration
	AuthBlock        time.Duration
	AuthBlockMax     time.Duration

	// Token bucket request limits per client address and per API key.
	RateLimitEnabled  bool
	RateLimitIPRate   float64
	RateLimitIPBurst  int
	RateLimitKeyRate  float64
	RateLimitKeyBurst int
}

// TLSEnabled reports whether the server terminates TLS itself.
func (c Config) TLSEnabled() bool {
	return len(c.TLSDomains) > 0 || c.TLSCertFile != "" || c.TLSKeyFile != ""
}

func Load() (Config, error) {
	c := Config{
		ListenAddr:    env("LISTEN_ADDR", ":8080"),
		LogLevel:      env("LOG_LEVEL", "info"),
		CORSOrigins:   corsOrigins(env("CORS_ORIGINS", "*")),
		MQTTEnabled:   !envBool("DISABLE_MQTT", false),
		MQTTHost:      env("MQTT_HOST", "mosquitto"),
		MQTTUsername:  env("MQTT_USERNAME", ""),
		MQTTPassword:  env("MQTT_PASSWORD", ""),
		MQTTTLS:       envBool("MQTT_TLS", false),
		MQTTNamespace: env("MQTT_NAMESPACE", ""),
		PublicURL:     env("PUBLIC_URL", ""),
		KeyCacheTTL:   30 * time.Second,
		TLSDomains:    splitList(env("TLS_DOMAIN", "")),
		TLSEmail:      env("TLS_EMAIL", ""),
		TLSCertFile:   env("TLS_CERT_FILE", ""),
		TLSKeyFile:    env("TLS_KEY_FILE", ""),
		DataDir:       env("DATA_DIR", "/data"),
		UpdateCheck:   !envBool("DISABLE_UPDATE_CHECK", false),
		Notifications: !envBool("DISABLE_NOTIFICATIONS", false),
		RelayURL:      strings.TrimRight(env("RELAY_URL", DefaultRelayURL), "/"),

		TrustedProxies:   splitList(env("TRUSTED_PROXIES", "")),
		AuthBlockEnabled: !envBool("DISABLE_AUTH_BLOCK", false),
		RateLimitEnabled: !envBool("DISABLE_RATE_LIMIT", false),
	}
	if envBool("DISABLE_RELAY", false) {
		c.RelayURL = ""
	}
	if c.RelayURL != "" {
		if u, err := url.Parse(c.RelayURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return c, fmt.Errorf("config: RELAY_URL must be an http or https URL")
		}
	}
	if c.TLSEnabled() && os.Getenv("LISTEN_ADDR") == "" {
		c.ListenAddr = ":8443"
	}
	if c.PublicURL == "" && len(c.TLSDomains) > 0 {
		c.PublicURL = "https://" + c.TLSDomains[0]
	}

	defaultMQTTPort := 1883
	if c.MQTTTLS {
		defaultMQTTPort = 8883
	}
	var err error
	hours, err := envInt("DATA_STALE_HOURS", 24)
	if err != nil {
		return c, err
	}
	if hours < 1 {
		return c, fmt.Errorf("config: DATA_STALE_HOURS must be at least 1")
	}
	c.DataStaleAfter = time.Duration(hours) * time.Hour

	if c.MQTTPort, err = envInt("MQTT_PORT", defaultMQTTPort); err != nil {
		return c, err
	}
	if err = c.loadLimits(); err != nil {
		return c, err
	}

	if u := os.Getenv("DATABASE_URL"); u != "" {
		c.DatabaseURL = u
	} else {
		port, err := envInt("DATABASE_PORT", 5432)
		if err != nil {
			return c, err
		}
		u := url.URL{
			Scheme: "postgres",
			User:   url.UserPassword(env("DATABASE_USER", "teslamate"), env("DATABASE_PASS", "")),
			Host:   fmt.Sprintf("%s:%d", env("DATABASE_HOST", "database"), port),
			Path:   "/" + env("DATABASE_NAME", "teslamate"),
		}
		q := u.Query()
		q.Set("sslmode", env("DATABASE_SSL", "disable"))
		q.Set("application_name", "tesymate-server")
		u.RawQuery = q.Encode()
		c.DatabaseURL = u.String()
	}
	return c, nil
}

// loadLimits reads the brute-force and rate limit settings. The defaults stay far above what
// the app sends: about ten parallel requests when a screen opens, one live stream per screen,
// and a state refresh every minute.
func (c *Config) loadLimits() error {
	var err error
	if c.AuthFailLimit, err = envInt("AUTH_FAIL_LIMIT", 10); err != nil {
		return err
	}
	if c.AuthFailLimit < 1 {
		return fmt.Errorf("config: AUTH_FAIL_LIMIT must be at least 1")
	}
	for _, d := range []struct {
		key string
		def time.Duration
		dst *time.Duration
	}{
		{"AUTH_FAIL_WINDOW", 10 * time.Minute, &c.AuthFailWindow},
		{"AUTH_BLOCK_DURATION", 15 * time.Minute, &c.AuthBlock},
		{"AUTH_BLOCK_MAX", 24 * time.Hour, &c.AuthBlockMax},
	} {
		if *d.dst, err = envDuration(d.key, d.def); err != nil {
			return err
		}
	}
	if c.AuthBlockMax < c.AuthBlock {
		return fmt.Errorf("config: AUTH_BLOCK_MAX must not be shorter than AUTH_BLOCK_DURATION")
	}
	if c.RateLimitIPRate, err = envPositiveFloat("RATE_LIMIT_IP_RPS", 10); err != nil {
		return err
	}
	if c.RateLimitKeyRate, err = envPositiveFloat("RATE_LIMIT_KEY_RPS", 10); err != nil {
		return err
	}
	if c.RateLimitIPBurst, err = envInt("RATE_LIMIT_IP_BURST", 200); err != nil {
		return err
	}
	if c.RateLimitKeyBurst, err = envInt("RATE_LIMIT_KEY_BURST", 200); err != nil {
		return err
	}
	if c.RateLimitIPBurst < 1 || c.RateLimitKeyBurst < 1 {
		return fmt.Errorf("config: RATE_LIMIT_IP_BURST and RATE_LIMIT_KEY_BURST must be at least 1")
	}
	return nil
}

// envDuration reads a Go duration ("15m", "24h").
func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("config: %s must be a positive duration such as 15m or 24h", key)
	}
	return d, nil
}

func envPositiveFloat(key string, def float64) (float64, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("config: %s must be a positive number", key)
	}
	return f, nil
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v, err := strconv.ParseBool(env(key, strconv.FormatBool(def)))
	if err != nil {
		return def
	}
	return v
}

func envInt(key string, def int) (int, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("config: %s must be an integer: %w", key, err)
	}
	return n, nil
}

// corsOrigins defaults to any origin. That is safe here because the API authenticates with a
// bearer key the browser never attaches on its own (no cookies), so a foreign page cannot make
// authorized requests. "none" disables cross-origin access entirely.
func corsOrigins(v string) []string {
	if strings.EqualFold(strings.TrimSpace(v), "none") {
		return nil
	}
	return splitList(v)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
