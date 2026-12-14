// Command tesymate-server runs the API, or manages API keys:
//
//	tesymate-server                         # serve (default)
//	tesymate-server keys create --name "iPhone" [--scopes read,live,write]
//	tesymate-server keys list
//	tesymate-server keys revoke <id>
//	tesymate-server doctor [--json] [--mqtt-wait 10s] [--no-reach]
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "time/tzdata" // IANA zones for ?tz= even on images without /usr/share/zoneinfo

	"github.com/tesymate/tesymate-server/internal/accel"
	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/config"
	"github.com/tesymate/tesymate-server/internal/doctor"
	"github.com/tesymate/tesymate-server/internal/httpapi"
	"github.com/tesymate/tesymate-server/internal/live"
	"github.com/tesymate/tesymate-server/internal/migrate"
	"github.com/tesymate/tesymate-server/internal/notify"
	"github.com/tesymate/tesymate-server/internal/pairing"
	"github.com/tesymate/tesymate-server/internal/ratelimit"
	"github.com/tesymate/tesymate-server/internal/store"
	"github.com/tesymate/tesymate-server/internal/tlsconf"
	"github.com/tesymate/tesymate-server/internal/versions"
)

// Set at build time: -ldflags "-X main.version=... -X main.commit=... -X main.buildDate=..."
var (
	version   = "dev"
	commit    = ""
	buildDate = "" // RFC 3339
)

// buildInfo reports the commit and build date from -ldflags, falling back to
// the VCS stamp Go embeds when built from a checkout.
func buildInfo() api.ServerBuild {
	b := api.ServerBuild{}
	goVersion := runtime.Version()
	b.GoVersion = &goVersion
	rev, date := commit, buildDate
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch {
			case s.Key == "vcs.revision" && rev == "":
				rev = s.Value
			case s.Key == "vcs.time" && date == "":
				date = s.Value
			}
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev != "" {
		b.Commit = &rev
	}
	if t, err := time.Parse(time.RFC3339, date); err == nil {
		b.Date = &t
	}
	return b
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if !errors.Is(err, errDoctorFailed) {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel)

	if len(args) > 0 && args[0] == "healthcheck" {
		return healthcheck(cfg)
	}
	if len(args) > 0 && args[0] == "doctor" {
		// Before connectDB and migrate.Up: doctor only reads.
		return doctorCommand(cfg, args[1:])
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := connectDB(ctx, cfg.DatabaseURL, log)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := migrate.Up(ctx, pool); err != nil {
		return err
	}
	keys := auth.NewStore(pool, cfg.KeyCacheTTL)

	if len(args) > 0 && args[0] == "keys" {
		return keysCommand(ctx, keys, pairing.NewStore(pool), args[1:])
	}
	if len(args) > 0 && args[0] != "serve" {
		return fmt.Errorf("unknown command %q", args[0])
	}
	return serve(ctx, cfg, log, pool, keys)
}

func serve(ctx context.Context, cfg config.Config, log *slog.Logger, pool *pgxpool.Pool, keys *auth.Store) error {
	st := store.New(pool)
	if v, err := st.SchemaVersion(ctx); err != nil {
		return fmt.Errorf("reading TeslaMate schema version (is this a TeslaMate database?): %w", err)
	} else if c := store.Compatibility(v); c != "supported" {
		log.Warn("TeslaMate schema version outside tested range", "version", v, "compatibility", c)
	}

	if ks, err := keys.List(ctx); err == nil && !hasActiveKey(ks) {
		log.Warn("no API keys yet; create one with: docker compose exec tesymate tesymate-server keys create --name my-phone")
	}

	// Analyze drives for speed statistics and the drive map in the background, so the first
	// request is fast.
	go func() {
		start := time.Now()
		n, err := st.FillDriveSpeed(ctx, nil)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("analyzing drive speeds", "err", err, "drives", n)
		case n > 0:
			log.Info("analyzed drive speeds", "drives", n, "took", time.Since(start).Round(time.Millisecond).String())
		}
		// Then simplify drive routes for the drive map. One after the other, so a small server
		// never scans the positions table twice at the same time.
		start = time.Now()
		all, _ := store.OpenRange(nil, nil)
		n, err = st.FillDriveRoutes(ctx, nil, all, 0)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("simplifying drive routes", "err", err, "drives", n)
		case n > 0:
			log.Info("simplified drive routes", "drives", n, "took", time.Since(start).Round(time.Millisecond).String())
		}
	}()

	hub := live.NewHub()
	if saved, err := st.LiveStates(ctx); err != nil {
		log.Warn("restoring live state", "err", err)
	} else {
		for id, fields := range saved {
			hub.Restore(id, fields)
		}
	}
	persistCtx, stopPersist := context.WithCancel(context.Background())
	persistDone := make(chan struct{})
	go func() {
		defer close(persistDone)
		hub.RunPersist(persistCtx, 30*time.Second, st.SaveLiveState, func(err error) {
			log.Warn("saving live state", "err", err)
		})
	}()
	// Runs before the deferred MQTT close and pool close, so the last changes reach the database.
	defer func() { stopPersist(); <-persistDone }()
	var mq *live.MQTT
	if cfg.MQTTEnabled {
		mq = live.Connect(live.MQTTConfig{
			Host: cfg.MQTTHost, Port: cfg.MQTTPort, Username: cfg.MQTTUsername,
			Password: cfg.MQTTPassword, TLS: cfg.MQTTTLS, Namespace: cfg.MQTTNamespace,
		}, hub, log)
		defer mq.Close()
	}

	limits, err := buildLimits(cfg)
	if err != nil {
		return err
	}
	if limits != nil {
		log.Info("request limits", "auth_block", limits.Guard != nil, "rate_limit", limits.PerIP != nil,
			"trusted_proxies", cfg.TrustedProxies)
	}

	var updates *versions.Checker
	if cfg.UpdateCheck {
		updates = versions.NewChecker("tesymate-server/"+version, log)
		go updates.Run(ctx)
	}

	srv := &httpapi.Server{
		Version: version, Build: buildInfo(), Updates: updates,
		Store: st, Keys: keys, Hub: hub, MQTT: mq, Log: log, DataStaleAfter: cfg.DataStaleAfter,
		Limits: limits, Pairings: pairing.NewStore(pool),
	}
	if mq != nil {
		srv.Accel = accel.New(hub, st, log)
	}
	// The server's own random ID (feature server_id), made on first start whether or not the
	// relay is on; the relay identity below is the same row. Without it the app simply skips
	// what needs it, so a failure here does not stop the server.
	if id, _, err := (&notify.PGStore{DB: pool}).RelayIdentity(ctx); err != nil {
		log.Warn("server identity unavailable", "err", err)
	} else {
		srv.ServerID = id
	}
	if cfg.Notifications {
		n, err := startNotifications(ctx, cfg, log, pool, st, keys, hub, mq, updates, srv)
		if err != nil {
			return err
		}
		srv.Notify = n
	}
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(cfg.CORSOrigins),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second, // SSE handler lifts this per request
		IdleTimeout:       120 * time.Second,
	}

	tlsCfg, err := tlsconf.Config(tlsconf.Options{
		Domains: cfg.TLSDomains, Email: cfg.TLSEmail,
		CertFile: cfg.TLSCertFile, KeyFile: cfg.TLSKeyFile,
		CacheDir: filepath.Join(cfg.DataDir, "certs"),
	})
	if err != nil {
		return err
	}
	httpSrv.TLSConfig = tlsCfg

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.ListenAddr, "tls", tlsCfg != nil, "domains", cfg.TLSDomains, "version", version)
		if tlsCfg != nil {
			errc <- httpSrv.ListenAndServeTLS("", "")
		} else {
			errc <- httpSrv.ListenAndServe()
		}
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// startNotifications wires the event engine, direct channels and the relay
// client, and starts the engine in the background.
func startNotifications(ctx context.Context, cfg config.Config, log *slog.Logger, pool *pgxpool.Pool, st *store.Store, keys *auth.Store,
	hub *live.Hub, mq *live.MQTT, updates *versions.Checker, srv *httpapi.Server) (*httpapi.Notifications, error) {
	ns := &notify.PGStore{DB: pool}
	n := &httpapi.Notifications{Store: ns, RelayURL: cfg.RelayURL}
	if cfg.RelayURL != "" {
		id, key, err := ns.RelayIdentity(ctx)
		if err != nil {
			return nil, fmt.Errorf("relay identity: %w", err)
		}
		n.Relay = &notify.Relay{BaseURL: cfg.RelayURL, ServerID: id, Key: key}
	}
	e := &notify.Engine{
		Store: ns, Relay: n.Relay, Log: log,
		Sender: &notify.Sender{UserAgent: "tesymate-server/" + version},
		CarNames: func(ctx context.Context) (map[int32]notify.CarLabel, error) {
			cars, err := st.Cars(ctx)
			out := map[int32]notify.CarLabel{}
			for _, c := range cars {
				l := notify.CarLabel{VIN: c.Vin}
				if c.Name != nil {
					l.Name = strings.TrimSpace(*c.Name)
				}
				out[c.Id] = l
			}
			return out, err
		},
		Units: func(ctx context.Context) (notify.Units, error) {
			s, err := st.Settings(ctx)
			return notify.Units{
				Length:      string(s.UnitOfLength),
				Temperature: string(s.UnitOfTemperature),
				Pressure:    string(s.UnitOfPressure),
			}, err
		},
		DataHealth: func(ctx context.Context, carID int32) (notify.DataHealth, bool) {
			ds, ok := srv.EvaluateDataStatus(ctx, carID)
			if !ok {
				return notify.DataHealth{}, false
			}
			return notify.DataHealth{Stale: ds.Stale, Reason: ds.Reason, ThresholdHours: int(ds.Threshold / time.Hour)}, true
		},
	}
	if mq != nil {
		e.Snapshots = hub.Snapshots
		e.MQTTConnected = mq.Connected
	}
	e.Version = version
	e.PingDB = pool.Ping
	e.Keys = func(ctx context.Context) ([]notify.KeyInfo, error) {
		ks, err := keys.List(ctx)
		out := make([]notify.KeyInfo, 0, len(ks))
		for _, k := range ks {
			out = append(out, notify.KeyInfo{ID: k.ID, Name: k.Name, CreatedAt: k.CreatedAt})
		}
		return out, err
	}
	e.Summary = func(ctx context.Context, carID int32, from, to time.Time) (notify.Summary, error) {
		s, err := st.StatsSummary(ctx, carID, store.Range{From: from, To: to})
		return notify.Summary{
			Drives: s.Drives.Count, DistanceKm: s.Drives.DistanceKm, DurationMin: s.Drives.DurationMin,
			EnergyUsedKwh: s.Drives.EnergyUsedKwh,
			Charges:       s.Charges.Count, EnergyAddedKwh: s.Charges.EnergyAddedKwh,
			ChargingEfficiency: s.Charges.ChargingEfficiency,
		}, err
	}
	e.CarStatus = func(ctx context.Context, carID int32) (notify.CarStatus, error) {
		s, err := st.DailyStatus(ctx, carID)
		return notify.CarStatus{Place: s.Place, ParkedSince: s.ParkedSince, TempsAt: s.TempsAt, InsideC: s.InsideC, OutsideC: s.OutsideC}, err
	}
	e.CarEfficiency = func(ctx context.Context, carID int32) (float64, bool, error) {
		c, err := st.Car(ctx, carID)
		if err != nil || c.EfficiencyKwhPerKm == nil {
			return 0, false, err
		}
		return *c.EfficiencyKwhPerKm, true, nil
	}
	e.ChargeSession = func(ctx context.Context, carID int32, at time.Time) (notify.ChargeSession, bool, error) {
		c, ok, err := st.LatestChargeSession(ctx, carID, at)
		return notify.ChargeSession{ID: c.ID, Start: c.Start, End: c.End, StartLevel: c.StartLevel, AddedKwh: c.AddedKwh, UsedKwh: c.UsedKwh}, ok, err
	}
	if updates != nil {
		e.Releases = func(ctx context.Context) notify.Releases {
			var r notify.Releases
			status := updates.Status()
			if versions.ServerUpdate(version, status.Server) {
				r.ServerUpdate = status.Server.Version
			}
			schema, err := st.SchemaVersion(ctx)
			if err != nil {
				return r
			}
			if versions.TeslaMateUpdate(schema, status.TeslaMate) {
				r.TeslaMateUpdate = status.TeslaMate.Version
			}
			if store.Compatibility(schema) == "unsupported_older" {
				r.TeslaMateRequired = versions.TeslaMateMinVersion(store.MinSchemaVersion)
			}
			return r
		}
	}
	n.Engine = e
	go e.Run(ctx)
	log.Info("notifications", "relay", cfg.RelayURL != "", "live", mq != nil)
	return n, nil
}

func connectDB(ctx context.Context, url string, log *slog.Logger) (*pgxpool.Pool, error) {
	pcfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database config: %w", err)
	}
	pcfg.MaxConns = 8
	// Server-side date math (date_trunc etc.) must use UTC, like TeslaMate's data.
	pcfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return nil, err
	}
	// The database container may still be starting in a fresh compose stack.
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		if attempt == 20 || ctx.Err() != nil {
			pool.Close()
			return nil, fmt.Errorf("database unreachable: %w", err)
		}
		log.Info("waiting for database", "attempt", attempt, "err", err)
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
		}
	}
}

func keysCommand(ctx context.Context, keys *auth.Store, pairings *pairing.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: keys create|pair|list|revoke")
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("keys create", flag.ContinueOnError)
		name := fs.String("name", "", "a label for the key, e.g. the device name")
		scopes := fs.String("scopes", "read,live,write", "comma-separated: read, live, write, commands")
		// Older servers printed a pairing QR code for this URL. The QR code is gone (cameras
		// that do not know the tesymate:// link sent it, key included, to a web search); the
		// flag stays so existing scripts keep working.
		_ = fs.String("url", "", "ignored; kept for older scripts")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*name) == "" {
			return errors.New("--name is required")
		}
		sc, err := auth.ParseScopes(*scopes)
		if err != nil {
			return err
		}
		plaintext, k, err := keys.Create(ctx, *name, sc)
		if err != nil {
			return err
		}
		fmt.Printf("Created key %q (id %s, scopes %v)\n\n  %s\n\nStore it now; it cannot be shown again.\n", k.Name, k.ID, k.Scopes, plaintext)
		fmt.Println("\nTip: no key to copy needed: choose \"Easy pairing\" in the app and run the `keys pair` command it shows.")
		return nil
	case "pair":
		return pairCommand(ctx, keys, pairings, args[1:])
	case "list":
		ks, err := keys.List(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tPREFIX\tSCOPES\tCREATED\tLAST USED\tSTATUS")
		for _, k := range ks {
			status, last := "active", "never"
			if k.RevokedAt != nil {
				status = "revoked"
			}
			if k.LastUsedAt != nil {
				last = k.LastUsedAt.Format(time.DateTime)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s…\t%v\t%s\t%s\t%s\n", k.ID, k.Name, k.Prefix, k.Scopes,
				k.CreatedAt.Format(time.DateTime), last, status)
		}
		return tw.Flush()
	case "revoke":
		if len(args) != 2 {
			return errors.New("usage: keys revoke <id>")
		}
		if err := keys.Revoke(ctx, args[1]); err != nil {
			return err
		}
		fmt.Println("Revoked. Running servers stop accepting it within 30 seconds.")
		return nil
	default:
		return fmt.Errorf("unknown keys subcommand %q", args[0])
	}
}

// pairCommand approves an easy-pairing code shown in the app: keys pair ABCD-2345 [--name] [--scopes].
func pairCommand(ctx context.Context, keys *auth.Store, pairings *pairing.Store, args []string) error {
	fs := flag.NewFlagSet("keys pair", flag.ContinueOnError)
	name := fs.String("name", "", "a label for the key (default: the device name the app sent)")
	scopes := fs.String("scopes", "read,live,write", "comma-separated: read, live, write, commands")
	// The code may come before or after the flags (keys pair ABCD-2345 --name "My phone"), and
	// may be typed with a space, which the shell splits in two: keys pair ABCD 2345.
	var parts []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		parts, args = append(parts, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(parts) == 0 {
		parts = fs.Args()
	}
	code := strings.Join(parts, "")
	if code == "" {
		// keys pair on its own: ask for the code. Without input (a script, exec -T) this returns
		// at once instead of waiting.
		fmt.Fprint(os.Stderr, "Code shown in the app (e.g. ABCD-2345): ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		code = strings.TrimSpace(line)
	}
	if code == "" {
		return errors.New("usage: keys pair <code shown in the app> [--name NAME] [--scopes read,live,write]")
	}
	sc, err := auth.ParseScopes(*scopes)
	if err != nil {
		return err
	}
	a, err := pairings.Approve(ctx, keys, code, *name, sc)
	if errors.Is(err, pairing.ErrNotFound) {
		return fmt.Errorf("no phone is waiting with code %s. A code is valid for one minute: tap \"New code\" in the app and run the new command",
			strings.TrimSpace(code))
	}
	if err != nil {
		return err
	}
	device := a.DeviceName
	if device == "" {
		device = "a phone"
	}
	from := ""
	if a.Client != "" {
		from = " from " + a.Client
	}
	fmt.Printf("Paired %s%s (asked %s ago).\nCreated key %q (id %s, scopes %v); the app connects within a few seconds.\n"+
		"Not you? Revoke it: tesymate-server keys revoke %s\n",
		device, from, time.Since(a.Requested).Round(time.Second), a.Key.Name, a.Key.ID, a.Key.Scopes, a.Key.ID)
	return nil
}

// errDoctorFailed makes main exit non-zero without printing more.
var errDoctorFailed = errors.New("doctor found problems")

func doctorCommand(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the results as JSON")
	wait := fs.Duration("mqtt-wait", 10*time.Second, "how long to wait for TeslaMate MQTT messages")
	noReach := fs.Bool("no-reach", false, "do not request PUBLIC_URL/v1/server")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rs := doctor.Run(ctx, cfg, doctor.Options{MQTTWait: *wait, SkipReach: *noReach})
	if *asJSON {
		if err := doctor.WriteJSON(os.Stdout, rs); err != nil {
			return err
		}
	} else {
		doctor.WriteText(os.Stdout, rs)
	}
	if doctor.HasFail(rs) {
		return errDoctorFailed
	}
	return nil
}

// healthcheck is used by the Docker HEALTHCHECK; the distroless image has no curl.
func healthcheck(cfg config.Config) error {
	port := cfg.ListenAddr[strings.LastIndex(cfg.ListenAddr, ":")+1:]
	c := http.Client{Timeout: 4 * time.Second}
	scheme := "http"
	if cfg.TLSEnabled() {
		scheme = "https"
		serverName := ""
		if len(cfg.TLSDomains) > 0 {
			serverName = cfg.TLSDomains[0] // autocert selects the certificate by SNI
		}
		// Loopback only: the certificate names the public domain, not 127.0.0.1.
		c.Transport = &http.Transport{TLSClientConfig: &tls.Config{ServerName: serverName, InsecureSkipVerify: true}} //nolint:gosec
	}
	resp, err := c.Get(scheme + "://127.0.0.1:" + port + "/v1/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health status %d", resp.StatusCode)
	}
	return nil
}

func hasActiveKey(ks []auth.Key) bool {
	for _, k := range ks {
		if k.RevokedAt == nil {
			return true
		}
	}
	return false
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		l = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}

// buildLimits turns the limit settings into the HTTP layer's Limits (nil when all are off).
func buildLimits(cfg config.Config) (*httpapi.Limits, error) {
	proxies, err := ratelimit.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("config: TRUSTED_PROXIES: %w", err)
	}
	if !cfg.AuthBlockEnabled && !cfg.RateLimitEnabled {
		return nil, nil
	}
	l := &httpapi.Limits{Proxies: proxies}
	if cfg.AuthBlockEnabled {
		l.Guard = ratelimit.NewGuard(ratelimit.GuardConfig{
			Limit: cfg.AuthFailLimit, Window: cfg.AuthFailWindow,
			Block: cfg.AuthBlock, MaxBlock: cfg.AuthBlockMax,
		})
	}
	if cfg.RateLimitEnabled {
		l.PerIP = ratelimit.NewBuckets(cfg.RateLimitIPRate, cfg.RateLimitIPBurst, 0)
		l.PerKey = ratelimit.NewBuckets(cfg.RateLimitKeyRate, cfg.RateLimitKeyBurst, 0)
		// Easy pairing needs one code per attempt: five at once, then one every ten seconds.
		l.Pairing = ratelimit.NewBuckets(0.1, 5, 0)
	}
	return l, nil
}
