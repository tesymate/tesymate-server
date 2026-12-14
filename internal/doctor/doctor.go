// Package doctor checks an installation (database, MQTT, TeslaMate version, PUBLIC_URL) and
// suggests fixes. It only reads: it never migrates or writes.
package doctor

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tesymate/tesymate-server/internal/config"
	"github.com/tesymate/tesymate-server/internal/migrate"
	"github.com/tesymate/tesymate-server/internal/store"
	"github.com/tesymate/tesymate-server/internal/versions"
)

type Status string

const (
	OK   Status = "ok"
	Warn Status = "warn"
	Fail Status = "fail"
	Skip Status = "skip"
)

// Result is one check's outcome. Hint says how to fix a warning or failure.
type Result struct {
	Check   string `json:"check"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Options tune the network checks.
type Options struct {
	MQTTWait   time.Duration // how long to wait for TeslaMate messages
	SkipReach  bool          // do not request PUBLIC_URL/v1/server
	HTTPClient *http.Client
}

// Run performs all checks.
func Run(ctx context.Context, cfg config.Config, opt Options) []Result {
	var out []Result
	out = append(out, checkDatabase(ctx, cfg.DatabaseURL)...)
	out = append(out, checkMQTT(ctx, cfg, opt.MQTTWait))
	pub := CheckPublicURL(cfg.PublicURL)
	out = append(out, pub...)
	if !opt.SkipReach && cfg.PublicURL != "" && !HasFail(pub) {
		out = append(out, checkReachable(ctx, opt.HTTPClient, cfg.PublicURL))
	}
	return out
}

// HasFail reports whether any result failed.
func HasFail(rs []Result) bool {
	for _, r := range rs {
		if r.Status == Fail {
			return true
		}
	}
	return false
}

// --- database ---

func checkDatabase(ctx context.Context, dsn string) []Result {
	pcfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return []Result{{"database", Fail, "invalid database settings: " + err.Error(),
			"Check DATABASE_URL, or DATABASE_HOST/PORT/USER/PASS/NAME."}}
	}
	pcfg.MaxConns = 2
	pcfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on" // belt and braces: read only
	host := fmt.Sprintf("%s:%d/%s as %s", pcfg.ConnConfig.Host, pcfg.ConnConfig.Port, pcfg.ConnConfig.Database, pcfg.ConnConfig.User)
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err == nil {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = pool.Ping(pctx)
		cancel()
		defer pool.Close()
	}
	if err != nil {
		return []Result{DatabaseConnectResult(host, err),
			{"teslamate_version", Skip, "skipped: no database connection", ""},
			{"tesymate_schema", Skip, "skipped: no database connection", ""}}
	}
	out := []Result{{"database", OK, "connected to " + host, ""}}

	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var cars int
	if err := pool.QueryRow(qctx, `SELECT count(*) FROM public.cars`).Scan(&cars); err != nil {
		out = append(out, Result{"teslamate_tables", Fail, "cannot read TeslaMate's cars table: " + err.Error(),
			"Point DATABASE_NAME at TeslaMate's database and use TeslaMate's database user."})
	} else if cars == 0 {
		out = append(out, Result{"teslamate_tables", Warn, "TeslaMate's tables are readable but hold no cars",
			"Sign in to Tesla in TeslaMate's web interface so it starts recording."})
	} else {
		out = append(out, Result{"teslamate_tables", OK, fmt.Sprintf("TeslaMate tables readable, %d car(s)", cars), ""})
	}

	var schema int64
	if err := pool.QueryRow(qctx, `SELECT COALESCE(max(version), 0) FROM public.schema_migrations`).Scan(&schema); err != nil {
		out = append(out, Result{"teslamate_version", Fail, "cannot read TeslaMate's schema_migrations: " + err.Error(),
			"Is this TeslaMate's database? Start TeslaMate once so it creates its tables."})
	} else {
		out = append(out, TeslaMateResult(schema))
	}

	if old, err := migrate.PreRelease(qctx, pool); err == nil && old {
		out = append(out, PreReleaseResult())
		return out
	}
	exists, applied, err := migrate.Applied(qctx, pool)
	latest, lerr := migrate.Latest()
	if err == nil {
		err = lerr
	}
	out = append(out, MigrationsResult(exists, applied, latest, err))
	return out
}

// DatabaseConnectResult turns a connection error into a failure with a fitting hint.
func DatabaseConnectResult(host string, err error) Result {
	msg := strings.Join(strings.Fields(err.Error()), " ") // pgx lists each address on its own line
	hint := "Check DATABASE_HOST, DATABASE_PORT and that the database container is running."
	switch {
	case strings.Contains(msg, "password authentication failed"), strings.Contains(msg, "SQLSTATE 28P01"):
		hint = "Use the same DATABASE_USER and DATABASE_PASS as TeslaMate."
	case strings.Contains(msg, "does not exist") && strings.Contains(msg, "database"):
		hint = "Set DATABASE_NAME to TeslaMate's database (usually teslamate)."
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "server misbehaving"):
		hint = "DATABASE_HOST does not resolve. In docker compose use the service name of TeslaMate's database (usually database) and put both on the same network."
	case strings.Contains(msg, "SSL"), strings.Contains(msg, "tls"):
		hint = "Set DATABASE_SSL to match the server (disable, require or verify-full)."
	}
	return Result{"database", Fail, "cannot connect to " + host + ": " + msg, hint}
}

// TeslaMateResult compares TeslaMate's newest migration with the supported range.
func TeslaMateResult(schema int64) Result {
	name := fmt.Sprintf("schema %d", schema)
	if lo, hi := versions.TeslaMateVersion(schema); lo != "" {
		name = "TeslaMate " + lo
		if hi != "" {
			name += "–" + hi
		}
	}
	minVer := versions.TeslaMateMinVersion(store.MinSchemaVersion)
	switch store.Compatibility(schema) {
	case "unsupported_older":
		return Result{"teslamate_version", Fail, name + " is older than the oldest supported release (" + minVer + ")",
			"Update TeslaMate to " + minVer + " or newer."}
	case "untested_newer":
		return Result{"teslamate_version", Warn, name + " is newer than the last tested release",
			"It usually works. Update Tesymate server when a new release is out, and report problems."}
	}
	return Result{"teslamate_version", OK, name + " is supported", ""}
}

// PreReleaseResult reports a tesymate schema left by a pre-release server (migrate.ErrPreReleaseSchema).
func PreReleaseResult() Result {
	return Result{"tesymate_schema", Fail, "the tesymate schema was created by a pre-release server and cannot be upgraded",
		"Stop tesymate, run DROP SCHEMA tesymate CASCADE; in TeslaMate's database, start tesymate again and pair the phones again. TeslaMate's data is not affected."}
}

// MigrationsResult reports the state of Tesymate's own schema.
func MigrationsResult(exists bool, applied, latest int, err error) Result {
	switch {
	case err != nil:
		return Result{"tesymate_schema", Fail, "cannot read the tesymate schema: " + err.Error(),
			"Use TeslaMate's database user, which owns the database."}
	case !exists:
		return Result{"tesymate_schema", Warn, "the tesymate schema does not exist yet",
			"Start the server once; it creates the schema. If it fails, the database user needs the CREATE privilege."}
	case applied < latest:
		return Result{"tesymate_schema", Warn, fmt.Sprintf("migrations at %d of %d", applied, latest),
			"Start this server version once; it applies the missing migrations at startup."}
	case applied > latest:
		return Result{"tesymate_schema", Warn, fmt.Sprintf("migrations at %d, newer than this build (%d)", applied, latest),
			"A newer server ran against this database. That is fine, but update this server to match."}
	}
	return Result{"tesymate_schema", OK, fmt.Sprintf("migrations up to date (%d)", applied), ""}
}

// --- MQTT ---

func checkMQTT(ctx context.Context, cfg config.Config, wait time.Duration) Result {
	if !cfg.MQTTEnabled {
		return Result{"mqtt", Skip, "MQTT is turned off (DISABLE_MQTT)", "Live updates need MQTT; remove DISABLE_MQTT to turn it on."}
	}
	if wait <= 0 {
		wait = 10 * time.Second
	}
	broker := fmt.Sprintf("%s:%d", cfg.MQTTHost, cfg.MQTTPort)
	scheme := "tcp"
	if cfg.MQTTTLS {
		scheme = "ssl"
	}
	topic := "teslamate/cars/+/+"
	if cfg.MQTTNamespace != "" {
		topic = fmt.Sprintf("teslamate/%s/cars/+/+", cfg.MQTTNamespace)
	}
	var msgs atomic.Int64
	opts := mqtt.NewClientOptions().
		AddBroker(fmt.Sprintf("%s://%s", scheme, broker)).
		SetClientID(fmt.Sprintf("tesymate-doctor-%d", time.Now().UnixNano())).
		SetUsername(cfg.MQTTUsername).SetPassword(cfg.MQTTPassword).
		SetConnectTimeout(5 * time.Second).SetAutoReconnect(false)
	if cfg.MQTTTLS {
		opts.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	c := mqtt.NewClient(opts)
	tok := c.Connect()
	if !tok.WaitTimeout(6 * time.Second) {
		return MQTTResult(broker, topic, fmt.Errorf("timed out"), 0)
	}
	if err := tok.Error(); err != nil {
		return MQTTResult(broker, topic, err, 0)
	}
	defer c.Disconnect(100)
	sub := c.Subscribe(topic, 0, func(mqtt.Client, mqtt.Message) { msgs.Add(1) })
	if sub.WaitTimeout(5*time.Second) && sub.Error() != nil {
		return MQTTResult(broker, topic, sub.Error(), 0)
	}
	// TeslaMate publishes retained messages, so they arrive right after subscribing.
	t := time.NewTimer(wait)
	defer t.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for msgs.Load() == 0 {
		select {
		case <-ctx.Done():
			return MQTTResult(broker, topic, ctx.Err(), 0)
		case <-t.C:
			return MQTTResult(broker, topic, nil, 0)
		case <-tick.C:
		}
	}
	time.Sleep(300 * time.Millisecond) // let the rest of the retained burst arrive for the count
	return MQTTResult(broker, topic, nil, int(msgs.Load()))
}

// MQTTResult evaluates a broker connection attempt and the TeslaMate messages it received.
func MQTTResult(broker, topic string, err error, msgs int) Result {
	if err != nil {
		msg := err.Error()
		hint := "Check MQTT_HOST and MQTT_PORT and that Mosquitto is running."
		switch {
		case strings.Contains(msg, "not Authorized"), strings.Contains(msg, "bad user name or password"):
			hint = "Set MQTT_USERNAME and MQTT_PASSWORD to the credentials Mosquitto expects."
		case strings.Contains(msg, "no such host"):
			hint = "MQTT_HOST does not resolve. In docker compose use Mosquitto's service name (usually mosquitto)."
		case strings.Contains(msg, "tls"), strings.Contains(msg, "certificate"):
			hint = "Check MQTT_TLS and MQTT_PORT (1883 plain, 8883 TLS)."
		}
		return Result{"mqtt", Fail, "cannot use broker " + broker + ": " + msg, hint}
	}
	if msgs == 0 {
		return Result{"mqtt", Warn, "connected to " + broker + " but no messages on " + topic,
			"Check that TeslaMate publishes to this broker (its MQTT_HOST) and that MQTT_NAMESPACE matches TeslaMate's. A freshly started TeslaMate may not have published yet."}
	}
	return Result{"mqtt", OK, fmt.Sprintf("connected to %s, received %d TeslaMate message(s)", broker, msgs), ""}
}

// --- PUBLIC_URL ---

// CheckPublicURL validates PUBLIC_URL without network access.
func CheckPublicURL(raw string) []Result {
	const name = "public_url"
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []Result{{name, Warn, "PUBLIC_URL is not set",
			"Set PUBLIC_URL to the address phones use, e.g. https://tesymate.example.com, so doctor can check that phones reach it."}}
	}
	if !strings.Contains(raw, "://") {
		return []Result{{name, Fail, "PUBLIC_URL " + raw + " has no scheme", "Write it as https://" + raw + "."}}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return []Result{{name, Fail, "PUBLIC_URL " + raw + " is not a valid URL", "Use the form https://tesymate.example.com."}}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return []Result{{name, Fail, "PUBLIC_URL scheme " + u.Scheme + " is not http or https", "Use the form https://tesymate.example.com."}}
	}
	var out []Result
	base := u.Scheme + "://" + u.Host
	if p := strings.TrimRight(u.Path, "/"); p == "/v1" || strings.HasPrefix(p, "/v1/") {
		out = append(out, Result{name, Fail, "PUBLIC_URL includes the API path " + u.Path,
			"Drop the path: the app adds /v1 itself. Use " + base + "."})
	} else if u.RawQuery != "" || u.Fragment != "" {
		out = append(out, Result{name, Fail, "PUBLIC_URL has a query or fragment", "Use " + base + u.Path + "."})
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	local := host == "localhost" || strings.HasSuffix(host, ".localhost")
	if local {
		out = append(out, Result{name, Warn, "PUBLIC_URL points to localhost", "Phones cannot reach localhost. Use the LAN address or public domain of this machine."})
	} else if ip != nil && ip.IsLoopback() {
		out = append(out, Result{name, Warn, "PUBLIC_URL points to a loopback address", "Phones cannot reach " + host + ". Use the LAN address or public domain of this machine."})
	} else if ip != nil && ip.IsPrivate() {
		out = append(out, Result{name, Warn, "PUBLIC_URL is a private address, reachable only on your network",
			"Fine at home. For use on the road see remote-access.md (tunnel or reverse proxy)."})
	}
	if u.Scheme == "http" && !local && (ip == nil || !(ip.IsPrivate() || ip.IsLoopback())) {
		out = append(out, Result{name, Warn, "PUBLIC_URL uses plain http", "Use https so API keys are not sent in clear text."})
	}
	if len(out) == 0 {
		out = append(out, Result{name, OK, "PUBLIC_URL " + raw + " is well-formed", ""})
	}
	return out
}

func checkReachable(ctx context.Context, c *http.Client, raw string) Result {
	if c == nil {
		c = &http.Client{Timeout: 8 * time.Second}
	}
	target := strings.TrimRight(raw, "/") + "/v1/server"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Result{"public_url_reachable", Fail, err.Error(), ""}
	}
	resp, err := c.Do(req)
	if err != nil {
		return Result{"public_url_reachable", Warn, "cannot reach " + target + ": " + err.Error(),
			"Expected if the server is not running or this machine cannot reach its own public address. Otherwise check DNS, the port mapping and the reverse proxy."}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return ReachableResult(target, resp.StatusCode, body)
}

// ReachableResult evaluates the answer of GET PUBLIC_URL/v1/server.
func ReachableResult(target string, status int, body []byte) Result {
	const name = "public_url_reachable"
	var v struct {
		Version  *string  `json:"version"`
		Features []string `json:"features"`
	}
	isServer := json.Unmarshal(body, &v) == nil && v.Version != nil
	switch {
	case isServer && status == http.StatusOK:
		return Result{name, OK, target + " answers (server " + *v.Version + ")", ""}
	case status == http.StatusUnauthorized && json.Valid(body):
		return Result{name, OK, target + " answers (needs an API key)", ""}
	case status == http.StatusNotFound:
		return Result{name, Fail, fmt.Sprintf("%s answered 404", target),
			"Something other than Tesymate answers at PUBLIC_URL. Check the reverse proxy routes to this server and that PUBLIC_URL has no extra path."}
	case status >= 500:
		return Result{name, Fail, fmt.Sprintf("%s answered %d", target, status),
			"The reverse proxy cannot reach the server. Check its upstream address and port (LISTEN_ADDR)."}
	}
	return Result{name, Warn, fmt.Sprintf("%s answered %d with an unexpected body", target, status),
		"Check that PUBLIC_URL leads to this Tesymate server."}
}
