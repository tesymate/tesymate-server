package httpapi

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/notify"
)

// NotifyStore is what the notification endpoints need; *notify.PGStore implements it.
type NotifyStore interface {
	notify.Store
	SaveSettings(ctx context.Context, st notify.Settings) error
	Channel(ctx context.Context, id int32) (notify.Channel, error)
	CreateChannel(ctx context.Context, c notify.Channel) (notify.Channel, error)
	UpdateChannel(ctx context.Context, c notify.Channel) (notify.Channel, error)
	DeleteChannel(ctx context.Context, id int32) error
	SaveDevice(ctx context.Context, d notify.Device) (notify.Device, error)
}

// Notifications wires the notification endpoints (features notifications, notify_channels,
// encrypted_push). A nil *Notifications on the Server turns them off (DISABLE_NOTIFICATIONS).
type Notifications struct {
	Store    NotifyStore
	Engine   *notify.Engine
	Relay    *notify.Relay // nil when the relay is off: encrypted_push is not announced
	RelayURL string
}

// notifyFeatures are announced in GET /v1/server.
func (n *Notifications) features() []string {
	if n == nil {
		return nil
	}
	f := []string{"notifications", "notify_channels", "notify_params_schema", "notify_channel_draft_test", "notify_channels_all_events", "notify_charge_details", "notify_per_car"}
	if n.Relay != nil {
		// live_activity: iPhones that declare the capability get the iOS Live Activity.
		f = append(f, "encrypted_push", "live_activity")
	}
	return f
}

func (s *Server) notifyOn(w http.ResponseWriter) bool {
	if s.Notify == nil {
		problem(w, http.StatusNotFound, "not-found", "notifications are disabled on this server")
		return false
	}
	return true
}

func (s *Server) notifyFail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, notify.ErrNotFound) {
		problem(w, http.StatusNotFound, "not-found", "resource not found")
		return
	}
	s.fail(w, r, err)
}

func (s *Server) GetNotificationSettings(w http.ResponseWriter, r *http.Request) {
	if !s.notifyOn(w) {
		return
	}
	s.writeNotificationSettings(w, r)
}

func (s *Server) writeNotificationSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.Notify.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Every known key is listed with its effective value, so older apps keep reading the four
	// keys they know and newer apps get the full set.
	params := api.NotificationParams{}
	defs := make([]api.NotificationParamDef, 0, len(notify.ParamDefs))
	for _, d := range notify.ParamDefs {
		params[d.Key] = st.Params.Get(d.Key)
		defs = append(defs, api.NotificationParamDef{
			Key: d.Key, Type: d.Type, Unit: d.Unit, Integer: d.Integer,
			Min: d.Min, Max: d.Max, Step: d.Step, Default: d.Default, Off: d.Off,
			Label: notify.ParamLabel(d.Key, st.Language), PerCar: ptr(notify.PerCarParam(d.Key)),
		})
	}
	custom := make([]int32, 0, len(st.Cars))
	for id := range st.Cars {
		custom = append(custom, id)
	}
	slices.Sort(custom)
	out := api.NotificationSettings{
		Language:   st.Language,
		Languages:  &notify.Languages,
		Timezone:   &st.Timezone,
		Events:     make([]api.NotificationEventSetting, 0, len(notify.Catalog)),
		Params:     params,
		ParamDefs:  &defs,
		CustomCars: &custom,
	}
	for _, e := range notify.Catalog {
		out.Events = append(out.Events, api.NotificationEventSetting{
			Type: e.Type, Group: e.Group, Tier: e.Tier, Enabled: st.Enabled(e.Type),
			DefaultEnabled: ptr(!e.Off), Label: ptr(notify.TypeLabel(e.Type, st.Language)), PerCar: ptr(!e.Server),
		})
	}
	for _, k := range notify.Kinds {
		kind := api.NotificationChannelKind{Kind: k}
		for _, f := range notify.Fields(k) {
			kind.Fields = append(kind.Fields, struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
				Secret   bool   `json:"secret"`
			}{f.Name, f.Required, f.Secret})
		}
		out.ChannelKinds = append(out.ChannelKinds, kind)
	}
	out.Relay.Enabled = s.Notify.Relay != nil
	if s.Notify.Relay != nil {
		u := s.Notify.RelayURL
		out.Relay.Url = &u
		if ds, err := s.Notify.Store.Devices(r.Context()); err == nil && len(ds) > 0 {
			id := s.Notify.Relay.ServerID
			out.Relay.ServerId = &id
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) UpdateNotificationSettings(w http.ResponseWriter, r *http.Request) {
	var in api.NotificationSettingsUpdate
	if !s.notifyOn(w) || !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	st, err := s.Notify.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.Language != nil {
		st.Language = "en"
		if slices.Contains(notify.Languages, *in.Language) {
			st.Language = *in.Language
		}
	}
	if in.Timezone != nil {
		// Unknown names are stored as "" (the server's own zone) rather than rejected.
		st.Timezone = ""
		if _, err := time.LoadLocation(*in.Timezone); err == nil && *in.Timezone != "" && *in.Timezone != "Local" {
			st.Timezone = *in.Timezone
		}
	}
	// in.Units (feature notify_units) is accepted and ignored: notification units follow
	// TeslaMate's settings, so an older app's save still succeeds.
	if in.Events != nil {
		for _, e := range *in.Events {
			// Unknown types (from a newer app) are ignored rather than rejected.
			if !notify.Known(e.Type) {
				continue
			}
			st.SetEnabled(e.Type, e.Enabled)
		}
	}
	if in.Params != nil {
		p, msg := st.Params.Merge(*in.Params)
		if msg != "" {
			problem(w, http.StatusBadRequest, "bad-request", msg)
			return
		}
		st.Params = p
	}
	if err := s.Notify.Store.SaveSettings(r.Context(), st); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeNotificationSettings(w, r)
}

// notifyCar answers 404 for a car TeslaMate does not have. Without the TeslaMate store (the
// notification tests run with none) every car ID is accepted.
func (s *Server) notifyCar(w http.ResponseWriter, r *http.Request, carID int32) bool {
	return s.Store == nil || s.carExists(w, r, carID)
}

// GetNotificationCarSettings lists what applies to one car (feature notify_per_car).
func (s *Server) GetNotificationCarSettings(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.notifyOn(w) || !s.notifyCar(w, r, carID) {
		return
	}
	s.writeNotificationCarSettings(w, r, carID)
}

func (s *Server) writeNotificationCarSettings(w http.ResponseWriter, r *http.Request, carID int32) {
	all, err := s.Notify.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st := all.ForCar(carID)
	out := api.NotificationCarSettings{CarId: carID, Custom: all.CustomCar(carID), Params: api.NotificationParams{}}
	for _, e := range notify.Catalog {
		if e.Server {
			continue
		}
		out.Events = append(out.Events, api.NotificationEventSetting{
			Type: e.Type, Group: e.Group, Tier: e.Tier, Enabled: st.Enabled(e.Type),
			DefaultEnabled: ptr(!e.Off), Label: ptr(notify.TypeLabel(e.Type, st.Language)), PerCar: ptr(true),
		})
	}
	for _, d := range notify.ParamDefs {
		if notify.PerCarParam(d.Key) {
			out.Params[d.Key] = st.Params.Get(d.Key)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// UpdateNotificationCarSettings changes one car's own settings, starting them from the general
// ones on the first change.
func (s *Server) UpdateNotificationCarSettings(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	var in api.NotificationCarSettingsUpdate
	if !s.notifyOn(w) || !canWrite(w, r) || !decodeBody(w, r, &in) || !s.notifyCar(w, r, carID) {
		return
	}
	st, err := s.Notify.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st.StartCar(carID)
	if in.Events != nil {
		for _, e := range *in.Events {
			st.SetCarEnabled(carID, e.Type, e.Enabled) // unknown and server-wide types are ignored
		}
	}
	if in.Params != nil {
		if msg := st.MergeCarParams(carID, *in.Params); msg != "" {
			problem(w, http.StatusBadRequest, "bad-request", msg)
			return
		}
	}
	if err := s.Notify.Store.SaveSettings(r.Context(), st); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeNotificationCarSettings(w, r, carID)
}

// ResetNotificationCarSettings drops a car's own settings; the car follows the general ones.
// It does not check that the car still exists, so settings of a deleted car can be cleared.
func (s *Server) ResetNotificationCarSettings(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.notifyOn(w) || !canWrite(w, r) {
		return
	}
	st, err := s.Notify.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if st.CustomCar(carID) {
		delete(st.Cars, carID)
		if err := s.Notify.Store.SaveSettings(r.Context(), st); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ListNotificationChannels(w http.ResponseWriter, r *http.Request) {
	if !s.notifyOn(w) {
		return
	}
	cs, err := s.Notify.Store.Channels(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := api.NotificationChannelList{Items: make([]api.NotificationChannel, 0, len(cs))}
	for _, c := range cs {
		out.Items = append(out.Items, toAPIChannel(c))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) CreateNotificationChannel(w http.ResponseWriter, r *http.Request) {
	var in api.NotificationChannelInput
	if !s.notifyOn(w) || !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	// in.Events is accepted from older apps and ignored: channels follow the settings.
	c := notify.Channel{Kind: in.Kind, Name: strings.TrimSpace(in.Name), Enabled: in.Enabled == nil || *in.Enabled, Config: in.Config}
	if err := notify.ValidateChannel(&c); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	c, err := s.Notify.Store.CreateChannel(r.Context(), c)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPIChannel(c))
}

func (s *Server) UpdateNotificationChannel(w http.ResponseWriter, r *http.Request, id api.ChannelId) {
	var in api.NotificationChannelUpdate
	if !s.notifyOn(w) || !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	c, err := s.Notify.Store.Channel(r.Context(), id)
	if err != nil {
		s.notifyFail(w, r, err)
		return
	}
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	// in.Events is accepted from older apps and ignored: channels follow the settings.
	if in.Config != nil || in.ClearSecrets != nil {
		next := c.Config
		if in.Config != nil {
			next = mergeSecrets(c.Kind, c.Config, *in.Config)
		}
		if in.ClearSecrets != nil {
			next = maps.Clone(next)
			for _, k := range *in.ClearSecrets {
				delete(next, k)
			}
		}
		c.Config = next
	}
	if err := notify.ValidateChannel(&c); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	c, err = s.Notify.Store.UpdateChannel(r.Context(), c)
	if err != nil {
		s.notifyFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIChannel(c))
}

func (s *Server) DeleteNotificationChannel(w http.ResponseWriter, r *http.Request, id api.ChannelId) {
	if !s.notifyOn(w) || !canWrite(w, r) {
		return
	}
	if err := s.Notify.Store.DeleteChannel(r.Context(), id); err != nil {
		s.notifyFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) TestNotificationChannel(w http.ResponseWriter, r *http.Request, id api.ChannelId) {
	if !s.notifyOn(w) || !canWrite(w, r) {
		return
	}
	c, err := s.Notify.Store.Channel(r.Context(), id)
	if err != nil {
		s.notifyFail(w, r, err)
		return
	}
	res := api.NotificationTestResult{Ok: true}
	if err := s.Notify.Engine.TestChannel(r.Context(), c); err != nil {
		res.Ok = false
		msg := err.Error()
		res.Error = &msg
	}
	writeJSON(w, http.StatusOK, res)
}

// mergeSecrets returns config with the secrets left empty taken from saved: secrets are
// write-only, so a form that did not retype one means "keep it".
func mergeSecrets(kind string, saved, config map[string]string) map[string]string {
	secrets := notify.SecretFields(kind)
	next := map[string]string{}
	for k, v := range saved {
		if slices.Contains(secrets, k) {
			next[k] = v
		}
	}
	for k, v := range config {
		if slices.Contains(secrets, k) && strings.TrimSpace(v) == "" {
			continue
		}
		next[k] = v
	}
	return next
}

// TestNotificationChannelDraft tries settings from the form before they are saved (feature
// notify_channel_draft_test), so the app saves a channel only after a test went through.
func (s *Server) TestNotificationChannelDraft(w http.ResponseWriter, r *http.Request) {
	var in api.NotificationChannelTestInput
	if !s.notifyOn(w) || !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	c := notify.Channel{Kind: in.Kind, Name: "Tesymate", Enabled: true, Config: in.Config}
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.ChannelId != nil {
		saved, err := s.Notify.Store.Channel(r.Context(), *in.ChannelId)
		if err != nil {
			s.notifyFail(w, r, err)
			return
		}
		if saved.Kind != c.Kind {
			problem(w, http.StatusBadRequest, "bad-request", "channel_id is a channel of another kind")
			return
		}
		c.Config = mergeSecrets(c.Kind, saved.Config, in.Config)
	}
	if err := notify.ValidateChannel(&c); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	res := api.NotificationTestResult{Ok: true}
	if err := s.Notify.Engine.TestDraft(r.Context(), c); err != nil {
		res.Ok = false
		msg := err.Error()
		res.Error = &msg
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) ListNotificationDevices(w http.ResponseWriter, r *http.Request) {
	if !s.notifyOn(w) {
		return
	}
	ds, err := s.Notify.Store.Devices(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := api.NotificationDeviceList{Items: make([]api.NotificationDevice, 0, len(ds))}
	for _, d := range ds {
		out.Items = append(out.Items, toAPIDevice(d))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) RegisterNotificationDevice(w http.ResponseWriter, r *http.Request) {
	var in api.NotificationDeviceInput
	if !s.notifyOn(w) || !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	if s.Notify.Relay == nil {
		problem(w, http.StatusConflict, "relay-disabled", "relay notifications are disabled on this server (DISABLE_RELAY)")
		return
	}
	handle := strings.TrimSpace(in.DeviceHandle)
	if handle == "" || len(handle) > 100 {
		problem(w, http.StatusBadRequest, "bad-request", "device_handle must be 1 to 100 characters")
		return
	}
	key, err := notify.ParseDevicePublicKey(in.PublicKey)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	d := notify.Device{Handle: handle, PublicKey: key, Platform: in.Platform}
	if in.Capabilities != nil {
		for _, c := range *in.Capabilities {
			if c = strings.TrimSpace(c); c != "" && len(c) <= 32 && len(d.Capabilities) < 16 && !slices.Contains(d.Capabilities, c) {
				d.Capabilities = append(d.Capabilities, c)
			}
		}
	}
	if in.Name != nil {
		d.Name = truncate(strings.TrimSpace(*in.Name), 60)
	}
	// Register this server at the relay now, so the relay knows the key that signs the link token.
	if err := s.Notify.Relay.EnsureRegistered(r.Context()); err != nil {
		s.Log.WarnContext(r.Context(), "relay registration failed", "err", err)
		problem(w, http.StatusBadGateway, "relay-unreachable", "could not register this server with the relay; try again later")
		return
	}
	known := false
	if ds, err := s.Notify.Store.Devices(r.Context()); err == nil {
		known = slices.ContainsFunc(ds, func(x notify.Device) bool { return x.Handle == handle })
	}
	d, err = s.Notify.Store.SaveDevice(r.Context(), d)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !known && s.Notify.Engine != nil {
		// A new phone (not a re-registration): tell the owner's other devices and channels.
		ev := notify.Event{Type: notify.TypePhonePaired, Time: time.Now(), Data: map[string]any{"name": d.Name, "platform": d.Platform}}
		go s.Notify.Engine.Dispatch(context.WithoutCancel(r.Context()), ev)
	}
	writeJSON(w, http.StatusCreated, api.NotificationDeviceRegistration{
		Device: toAPIDevice(d), ServerId: s.Notify.Relay.ServerID, LinkToken: s.Notify.Relay.LinkToken(d.Handle),
	})
}

func (s *Server) DeleteNotificationDevice(w http.ResponseWriter, r *http.Request, handle api.DeviceHandle) {
	if !s.notifyOn(w) || !canWrite(w, r) {
		return
	}
	if err := s.Notify.Store.DeleteDevice(r.Context(), handle); err != nil {
		s.notifyFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) TestNotificationDevice(w http.ResponseWriter, r *http.Request, handle api.DeviceHandle) {
	if !s.notifyOn(w) || !canWrite(w, r) {
		return
	}
	ds, err := s.Notify.Store.Devices(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	i := slices.IndexFunc(ds, func(d notify.Device) bool { return d.Handle == handle })
	if i < 0 {
		problem(w, http.StatusNotFound, "not-found", "resource not found")
		return
	}
	status, err := s.Notify.Engine.TestDevice(r.Context(), ds[i])
	res := api.NotificationTestResult{Ok: err == nil && status == notify.ResultDelivered}
	if status != "" {
		res.Status = &status
	}
	if err != nil {
		msg := err.Error()
		res.Error = &msg
	}
	writeJSON(w, http.StatusOK, res)
}

func toAPIChannel(c notify.Channel) api.NotificationChannel {
	secrets := notify.SecretFields(c.Kind)
	out := api.NotificationChannel{
		Id: c.ID, Kind: c.Kind, Name: c.Name, Enabled: c.Enabled,
		// Always empty, which older apps read as "every enabled type".
		Config: map[string]string{}, SecretsSet: []string{}, Events: []string{},
		LastSuccessAt: c.LastSuccessAt, LastError: c.LastError, LastErrorAt: c.LastErrorAt,
	}
	for k, v := range c.Config {
		if slices.Contains(secrets, k) {
			out.SecretsSet = append(out.SecretsSet, k)
		} else {
			out.Config[k] = v
		}
	}
	slices.Sort(out.SecretsSet)
	return out
}

func toAPIDevice(d notify.Device) api.NotificationDevice {
	return api.NotificationDevice{DeviceHandle: d.Handle, Platform: d.Platform, Name: d.Name, CreatedAt: d.CreatedAt,
		LastStatus: d.LastStatus, LastSentAt: d.LastSentAt, Capabilities: ptr(caps(d.Capabilities))}
}

func ptr[T any](v T) *T { return &v }

func caps(c []string) []string {
	if c == nil {
		return []string{}
	}
	return c
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

func setInt(dst *int, v *int) {
	if v != nil {
		*dst = *v
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
