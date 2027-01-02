// Package httpapi implements the generated api.ServerInterface.
package httpapi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/tesymate/tesymate-server/internal/accel"
	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/live"
	"github.com/tesymate/tesymate-server/internal/problems"
	"github.com/tesymate/tesymate-server/internal/store"
	"github.com/tesymate/tesymate-server/internal/versions"
)

type Server struct {
	Version string
	Build   api.ServerBuild
	Updates *versions.Checker // nil when the update check is disabled
	Store   *store.Store
	Keys    KeyAuthenticator
	Hub     *live.Hub
	MQTT    *live.MQTT    // nil when MQTT is disabled
	Accel   *accel.Engine // live 0-100 timer; nil when MQTT is disabled
	Log     *slog.Logger
	// DataStaleAfter is the threshold of CarState.data_status (0 means the default, 24 h).
	DataStaleAfter time.Duration
	// Limits holds brute-force protection and rate limits (nil turns both off).
	Limits *Limits
	// Notify serves /v1/notifications (nil when notifications are disabled).
	Notify *Notifications
	// Pairings serves easy pairing, /v1/pairings (nil turns it off).
	Pairings Pairings
	// ServerID is this server's own random identifier (feature server_id); empty leaves it out.
	ServerID string
}

// KeyAuthenticator resolves a plaintext API key; *auth.Store implements it.
type KeyAuthenticator interface {
	Authenticate(ctx context.Context, plaintext string) (auth.Key, error)
}

var _ api.ServerInterface = (*Server)(nil)

func (s *Server) GetHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	dbErr := s.Store.Ping(ctx)
	mqttEnabled, mqttConnected := s.MQTT != nil, s.MQTT != nil && s.MQTT.Connected()
	h, code := health(dbErr, mqttEnabled, mqttConnected)
	writeJSON(w, code, h)
}

// healthService names this server in GET /v1/health, for clients that have no key yet.
const healthService = "tesymate"

// health builds the GET /v1/health answer: 503 only when the database is down, since nothing
// works without it; a broker that is down only degrades live data.
func health(dbErr error, mqttEnabled, mqttConnected bool) (api.Health, int) {
	service := healthService
	h := api.Health{Service: &service, Status: api.HealthStatusOk, Database: api.HealthDatabaseOk, Mqtt: api.HealthMqttDisabled}
	if dbErr != nil {
		h.Database, h.Status = api.HealthDatabaseDown, api.HealthStatusDegraded
	}
	if mqttEnabled {
		h.Mqtt = api.HealthMqttOk
		if !mqttConnected {
			h.Mqtt, h.Status = api.HealthMqttDown, api.HealthStatusDegraded
		}
	}
	code := http.StatusOK
	if h.Database == api.HealthDatabaseDown {
		code = http.StatusServiceUnavailable
	}
	return h, code
}

func (s *Server) GetServerInfo(w http.ResponseWriter, r *http.Request) {
	v, err := s.Store.SchemaVersion(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	info := api.ServerInfo{Version: s.Version, ApiVersion: "1", Features: []string{"stats", "tags", "versions", "tire_pressure", "data_status", "charge_kind_filter", "drive_analytics", "drive_map", "charge_analytics", "charge_map", "parked_analytics", "parked_map", "accel_runs", "notify_languages", "parked_address", "drive_temps", "year_review_story", "drive_place_filter", "stop_place_filter", "live_temps"}}
	info.Teslamate.SchemaVersion = v
	compat := store.Compatibility(v)
	info.Teslamate.Compatibility = api.ServerInfoTeslamateCompatibility(compat)
	if s.MQTT != nil {
		info.Features = append(info.Features, "live")
	}
	if s.MQTT != nil && s.Accel != nil {
		info.Features = append(info.Features, "accel_live")
	}
	info.Features = append(info.Features, s.Notify.features()...)
	if s.Pairings != nil {
		info.Features = append(info.Features, "pairing")
	}
	if s.ServerID != "" {
		id := s.ServerID
		info.ServerId = &id
		info.Features = append(info.Features, "server_id")
	}
	s.addVersions(r.Context(), &info, v, compat)
	s.addTeslaAuth(r.Context(), &info)
	writeJSON(w, http.StatusOK, info)
}

// addVersions fills the fields behind the "versions" feature. A failing
// database query leaves `database` out instead of failing the request.
func (s *Server) addVersions(ctx context.Context, info *api.ServerInfo, schema int64, compat string) {
	build := s.Build
	info.Build = &build

	if lo, hi := versions.TeslaMateVersion(schema); lo != "" {
		info.Teslamate.Version = &lo
		if hi != "" {
			info.Teslamate.VersionMax = &hi
		}
	}
	if m := versions.TeslaMateMinVersion(store.MinSchemaVersion); m != "" {
		info.Teslamate.MinVersion = &m
	}
	required := compat == "unsupported_older"
	info.Teslamate.UpdateRequired = &required

	if pg, size, err := s.Store.DatabaseInfo(ctx); err == nil {
		info.Database = &struct {
			PostgresVersion *string `json:"postgres_version,omitempty"`
			SizeBytes       *int64  `json:"size_bytes,omitempty"`
		}{&pg, &size}
	} else {
		s.Log.Warn("reading database info", "err", err)
	}

	info.UpdateCheck = &struct {
		CheckedAt *time.Time `json:"checked_at,omitempty"`
		Enabled   bool       `json:"enabled"`
	}{Enabled: s.Updates != nil}
	if s.Updates == nil {
		return
	}
	st := s.Updates.Status()
	if !st.CheckedAt.IsZero() {
		info.UpdateCheck.CheckedAt = &st.CheckedAt
	}
	if st.Server != nil {
		info.Update = releaseStatus(st.Server, versions.ServerUpdate(s.Version, st.Server))
	}
	if st.TeslaMate != nil {
		info.Teslamate.Update = releaseStatus(st.TeslaMate, versions.TeslaMateUpdate(schema, st.TeslaMate))
	}
}

func releaseStatus(r *versions.Release, available bool) *api.ReleaseStatus {
	out := &api.ReleaseStatus{Latest: r.Version, UpdateAvailable: available}
	if r.URL != "" {
		u := r.URL
		out.Url = &u
	}
	if !r.PublishedAt.IsZero() {
		p := r.PublishedAt
		out.PublishedAt = &p
	}
	return out
}

func (s *Server) GetMe(w http.ResponseWriter, r *http.Request) {
	k, _ := auth.FromContext(r.Context())
	out := api.ApiKeyInfo{Name: k.Name, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt}
	_ = out.Id.UnmarshalText([]byte(k.ID))
	for _, sc := range k.Scopes {
		out.Scopes = append(out.Scopes, api.Scope(sc))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) GetSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) ListCars(w http.ResponseWriter, r *http.Request) {
	cars, err := s.Store.Cars(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": cars})
}

func (s *Server) GetCar(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	c, err := s.Store.Car(r.Context(), carID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) GetCarState(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.carExists(w, r, carID) {
		return
	}
	m, err := s.currentState(r.Context(), carID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// currentState layers live MQTT fields over the last database position, so a
// freshly started server (or a broker missing retained topics) still returns
// a complete picture.
func (s *Server) currentState(ctx context.Context, carID int32) (map[string]any, error) {
	base, err := s.Store.LatestState(ctx, carID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	snap, live := s.Hub.Snapshot(carID)
	switch {
	case base == nil && !live:
		return nil, store.ErrNotFound
	case base == nil:
		base = snap
	case live:
		maps.Copy(base, snap)
	}
	if ds := s.dataStatus(ctx, carID); ds != nil {
		base["data_status"] = ds
	}
	return base, nil
}

func (s *Server) ListDrives(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.ListDrivesParams) {
	rng, cur, limit, ok := s.listArgs(w, r, p.From, p.To, p.Cursor, p.Limit)
	if !ok {
		return
	}
	places, ok := placeFilter(w, p.StartPlace, p.EndPlace, p.BothDirections)
	if !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	page, err := s.Store.Drives(r.Context(), carID, rng, cur, limit, f, places)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) GetDrive(w http.ResponseWriter, r *http.Request, carID api.CarId, driveID int64, p api.GetDriveParams) {
	maxPoints := 1000
	if p.MaxPoints != nil {
		maxPoints = min(max(*p.MaxPoints, 50), 5000)
	}
	s.applyRules(r, carID)
	d, err := s.Store.Drive(r.Context(), carID, driveID, maxPoints)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) ListCharges(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.ListChargesParams) {
	rng, cur, limit, ok := s.listArgs(w, r, p.From, p.To, p.Cursor, p.Limit)
	if !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	page, err := s.Store.Charges(r.Context(), carID, rng, cur, limit, f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) GetEfficiency(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetEfficiencyParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	if _, err := time.LoadLocation(tz); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	e, err := s.Store.Efficiency(r.Context(), carID, rng, tz)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) GetDriveAnalytics(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetDriveAnalyticsParams) {
	q := store.AnalyticsQuery{From: p.From, To: p.To, Bucket: store.BucketMonth, WeekStart: time.Monday}
	if _, err := store.OpenRange(p.From, p.To); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	q.Loc = loc
	if p.Bucket != nil {
		if !p.Bucket.Valid() {
			problem(w, http.StatusBadRequest, "bad-request", "bucket must be day, week or month")
			return
		}
		q.Bucket = string(*p.Bucket)
	}
	if p.WeekStart != nil {
		if *p.WeekStart < 0 || *p.WeekStart > 6 {
			problem(w, http.StatusBadRequest, "bad-request", "week_start must be 0 (Sunday) to 6 (Saturday)")
			return
		}
		q.WeekStart = time.Weekday(*p.WeekStart)
	}
	places, ok := placeFilter(w, p.StartPlace, p.EndPlace, p.BothDirections)
	if !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	q.Tags, q.Places = f, places
	s.applyRules(r, carID)
	out, err := s.Store.DriveAnalytics(r.Context(), carID, q, time.Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) GetDriveMap(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetDriveMapParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	limit := 5000
	if p.Limit != nil {
		limit = min(max(*p.Limit, 1), 10000)
	}
	places, ok := placeFilter(w, p.StartPlace, p.EndPlace, p.BothDirections)
	if !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.DriveMap(r.Context(), carID, rng, limit, f, places)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, out)
}

func (s *Server) GetDrivePlaces(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetDrivePlacesParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.DrivePlaces(r.Context(), carID, rng, f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, out)
}

// placeFilter parses the start_place/end_place/both_directions query parameters, answering 400 when they are invalid.
func placeFilter(w http.ResponseWriter, start, end *[]string, both *bool) (store.PlaceFilter, bool) {
	f, err := store.ParsePlaceFilter(start, end, both)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return f, false
	}
	return f, true
}

// stopPlaces parses the place query parameter, answering 400 when it is invalid.
func stopPlaces(w http.ResponseWriter, in *[]string) ([]string, bool) {
	at, err := store.ParseStopPlaces(in)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return nil, false
	}
	return at, true
}

func (s *Server) GetChargePlaces(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetChargePlacesParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	charger, ok := chargerParam(w, (*string)(p.Charger))
	if !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.ChargePlaces(r.Context(), carID, rng, charger, f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, out)
}

func (s *Server) GetParkedPlaces(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetParkedPlacesParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.ParkedPlaces(r.Context(), carID, rng)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, out)
}

// chargerParam checks an optional ac|dc charger filter; it writes the problem itself.
func chargerParam(w http.ResponseWriter, v *string) (string, bool) {
	if v == nil {
		return "", true
	}
	if *v != store.ChargerAC && *v != store.ChargerDC {
		problem(w, http.StatusBadRequest, "bad-request", "charger must be ac or dc")
		return "", false
	}
	return *v, true
}

func (s *Server) GetChargeAnalytics(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetChargeAnalyticsParams) {
	q := store.AnalyticsQuery{From: p.From, To: p.To, Bucket: store.BucketMonth, WeekStart: time.Monday}
	if _, err := store.OpenRange(p.From, p.To); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	q.Loc = loc
	if p.Bucket != nil {
		if !p.Bucket.Valid() {
			problem(w, http.StatusBadRequest, "bad-request", "bucket must be day, week or month")
			return
		}
		q.Bucket = string(*p.Bucket)
	}
	if p.WeekStart != nil {
		if *p.WeekStart < 0 || *p.WeekStart > 6 {
			problem(w, http.StatusBadRequest, "bad-request", "week_start must be 0 (Sunday) to 6 (Saturday)")
			return
		}
		q.WeekStart = time.Weekday(*p.WeekStart)
	}
	charger, ok := chargerParam(w, (*string)(p.Charger))
	if !ok {
		return
	}
	q.Charger = charger
	if q.Places.At, ok = stopPlaces(w, p.Place); !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	q.Tags = f
	s.applyRules(r, carID)
	out, err := s.Store.ChargeAnalytics(r.Context(), carID, q, time.Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) GetChargeMap(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetChargeMapParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	limit := 5000
	if p.Limit != nil {
		limit = min(max(*p.Limit, 1), 10000)
	}
	charger, ok := chargerParam(w, (*string)(p.Charger))
	if !ok {
		return
	}
	at, ok := stopPlaces(w, p.Place)
	if !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.ChargeMap(r.Context(), carID, rng, limit, charger, f, at)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, out)
}

func (s *Server) GetParkedAnalytics(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetParkedAnalyticsParams) {
	q := store.AnalyticsQuery{From: p.From, To: p.To, Bucket: store.BucketMonth, WeekStart: time.Monday}
	if _, err := store.OpenRange(p.From, p.To); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	q.Loc = loc
	if p.Bucket != nil {
		if !p.Bucket.Valid() {
			problem(w, http.StatusBadRequest, "bad-request", "bucket must be day, week or month")
			return
		}
		q.Bucket = string(*p.Bucket)
	}
	if p.WeekStart != nil {
		if *p.WeekStart < 0 || *p.WeekStart > 6 {
			problem(w, http.StatusBadRequest, "bad-request", "week_start must be 0 (Sunday) to 6 (Saturday)")
			return
		}
		q.WeekStart = time.Weekday(*p.WeekStart)
	}
	at, ok := stopPlaces(w, p.Place)
	if !ok {
		return
	}
	q.Places.At = at
	if !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.ParkedAnalytics(r.Context(), carID, q, time.Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) GetParkedMap(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetParkedMapParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	limit := 5000
	if p.Limit != nil {
		limit = min(max(*p.Limit, 1), 10000)
	}
	at, ok := stopPlaces(w, p.Place)
	if !ok {
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	out, err := s.Store.ParkedMap(r.Context(), carID, rng, limit, at)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, out)
}

func (s *Server) GetParkedDrain(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetParkedDrainParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	if _, err := time.LoadLocation(tz); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	d, err := s.Store.ParkedDrain(r.Context(), carID, rng, tz)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) GetChargingStats(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetChargingStatsParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	if _, err := time.LoadLocation(tz); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	d, err := s.Store.ChargingStats(r.Context(), carID, rng, tz)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) GetSoftwareHistory(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.carExists(w, r, carID) {
		return
	}
	h, err := s.Store.SoftwareHistory(r.Context(), carID, time.Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) GetPlaces(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetPlacesParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	pl, err := s.Store.Places(r.Context(), carID, rng)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pl)
}

func (s *Server) GetSpeedStats(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetSpeedStatsParams) {
	rng, err := store.OpenRange(p.From, p.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	st, err := s.Store.SpeedStats(r.Context(), carID, rng)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) GetYearReview(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetYearReviewParams) {
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	year := time.Now().In(loc).Year()
	if p.Year != nil {
		year = *p.Year
	}
	if !s.carExists(w, r, carID) {
		return
	}
	y, err := s.Store.YearReview(r.Context(), carID, year, tz)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, y)
}

func (s *Server) GetBatteryHealth(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	b, err := s.Store.BatteryHealth(r.Context(), carID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) ListTimeline(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.ListTimelineParams) {
	rng, _, limit, ok := s.listArgs(w, r, p.From, p.To, nil, p.Limit)
	if !ok {
		return
	}
	cur, err := store.DecodeTimelineCursor(p.Cursor)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	kinds, err := store.ParseKinds(p.Types)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	charger := ""
	if p.Charger != nil {
		if !p.Charger.Valid() {
			problem(w, http.StatusBadRequest, "bad-request", "unknown charger (use ac, dc)")
			return
		}
		charger = string(*p.Charger)
	}
	places, ok := placeFilter(w, p.StartPlace, p.EndPlace, p.BothDirections)
	if !ok {
		return
	}
	if places.At, ok = stopPlaces(w, p.Place); !ok {
		return
	}
	f, ok := tagFilter(w, p.Tags, p.Untagged)
	if !ok || !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	page, err := s.Store.Timeline(r.Context(), carID, rng, cur, limit, kinds, charger, f, places)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) GetCharge(w http.ResponseWriter, r *http.Request, carID api.CarId, chargeID int64) {
	s.applyRules(r, carID)
	c, err := s.Store.Charge(r.Context(), carID, chargeID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) GetStatsSummary(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetStatsSummaryParams) {
	rng, err := store.NewRange(p.From, p.To, time.Now())
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	out, err := s.Store.StatsSummary(r.Context(), carID, rng)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listArgs(w http.ResponseWriter, _ *http.Request, from, to *time.Time, cursor *string, lim *int) (store.Range, *store.Cursor, int, bool) {
	rng, err := store.OpenRange(from, to)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return rng, nil, 0, false
	}
	cur, err := store.DecodeCursor(cursor)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return rng, nil, 0, false
	}
	limit := 50
	if lim != nil {
		limit = min(max(*lim, 1), 200)
	}
	return rng, cur, limit, true
}

func (s *Server) carExists(w http.ResponseWriter, r *http.Request, carID int32) bool {
	if _, err := s.Store.Car(r.Context(), carID); err != nil {
		s.fail(w, r, err)
		return false
	}
	return true
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		problem(w, http.StatusNotFound, "not-found", "resource not found")
	case errors.As(err, new(store.InvalidError)):
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
	case errors.Is(err, store.ErrConflict):
		problem(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, context.Canceled):
		// client went away; nothing useful to send
	default:
		s.Log.ErrorContext(r.Context(), "request failed", "path", r.URL.Path, "err", err)
		problem(w, http.StatusInternalServerError, "internal", "internal server error")
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONCompressed gzips large responses (the drive map is mostly polyline text, which shrinks
// to about a third) when the client accepts it. Mobile HTTP stacks send and decode gzip on their own.
func writeJSONCompressed(w http.ResponseWriter, r *http.Request, code int, v any) {
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		writeJSON(w, code, v)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	w.WriteHeader(code)
	gz := gzip.NewWriter(w)
	_ = json.NewEncoder(gz).Encode(v)
	_ = gz.Close()
}

func problem(w http.ResponseWriter, code int, slug, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(api.Problem{
		Type:   problems.Type(slug),
		Title:  http.StatusText(code),
		Status: code,
		Detail: &detail,
	})
}

func (s *Server) GetTirePressure(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetTirePressureParams) {
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	rng, err := store.DailyRange(p.From, p.To, loc, time.Now(), store.BucketDay)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	bucket := store.TireBucket(rng)
	items, err := s.Store.TirePressure(r.Context(), carID, rng, loc.String(), bucket)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.TirePressureHistory{Tz: loc.String(), Bucket: api.TirePressureHistoryBucket(bucket), Items: items})
}

func (s *Server) GetStatsDaily(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.GetStatsDailyParams) {
	tz := "UTC"
	if p.Tz != nil && *p.Tz != "" {
		tz = *p.Tz
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+tz)
		return
	}
	bucket, err := store.ParseBucket((*string)(p.Bucket))
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	rng, err := store.DailyRange(p.From, p.To, loc, time.Now(), bucket)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.carExists(w, r, carID) {
		return
	}
	items, err := s.Store.StatsDaily(r.Context(), carID, rng, loc.String(), bucket)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.StatsDaily{Tz: loc.String(), Bucket: api.StatsDailyBucket(bucket), Items: items})
}
