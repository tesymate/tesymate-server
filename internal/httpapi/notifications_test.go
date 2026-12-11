package httpapi

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/notify"
)

func notifyServer(t *testing.T, relay bool) (*Server, *notify.MemStore) {
	t.Helper()
	ms := notify.NewMemStore()
	n := &Notifications{Store: ms, Engine: &notify.Engine{Store: ms, Sender: &notify.Sender{}, Log: slog.New(slog.DiscardHandler)}}
	if relay {
		id, key, _ := notify.NewIdentity()
		rs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
		}))
		t.Cleanup(rs.Close)
		n.Relay = &notify.Relay{BaseURL: rs.URL, ServerID: id, Key: key}
		n.RelayURL = rs.URL
		n.Engine.Relay = n.Relay
	}
	return &Server{Log: slog.New(slog.DiscardHandler), Notify: n}, ms
}

func ncall(t *testing.T, h func(http.ResponseWriter, *http.Request), method, body string, scopes ...auth.Scope) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	if len(scopes) == 0 {
		scopes = []auth.Scope{auth.ScopeRead, auth.ScopeWrite}
	}
	r = r.WithContext(auth.WithKey(r.Context(), auth.Key{Scopes: scopes}))
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestNotificationFeatures(t *testing.T) {
	var off *Notifications
	if f := off.features(); f != nil {
		t.Errorf("disabled: %v", f)
	}
	s, _ := notifyServer(t, false)
	if f := s.Notify.features(); strings.Join(f, ",") != "notifications,notify_channels,notify_params_schema,notify_channel_draft_test,notify_channels_all_events,notify_charge_details,notify_per_car" {
		t.Errorf("no relay: %v", f)
	}
	s, _ = notifyServer(t, true)
	if f := s.Notify.features(); strings.Join(f, ",") != "notifications,notify_channels,notify_params_schema,notify_channel_draft_test,notify_channels_all_events,notify_charge_details,notify_per_car,encrypted_push,live_activity" {
		t.Errorf("relay: %v", f)
	}
	w := ncall(t, (&Server{}).GetNotificationSettings, http.MethodGet, "")
	if w.Code != http.StatusNotFound {
		t.Errorf("disabled server answered %d", w.Code)
	}
}

func TestNotificationSettingsRoundTrip(t *testing.T) {
	s, _ := notifyServer(t, false)
	w := ncall(t, s.GetNotificationSettings, http.MethodGet, "")
	var got api.NotificationSettings
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || len(got.Events) != len(notify.Catalog) || got.Params["unlocked_minutes"] != 10 || got.Relay.Enabled {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body := `{"language":"tr","events":[{"type":"window_open","enabled":false},{"type":"from_the_future","enabled":false}],"params":{"drain_percent":8},"extra":1}`
	w = ncall(t, s.UpdateNotificationSettings, http.MethodPut, body)
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.Language != "tr" || got.Params["drain_percent"] != 8 || got.Params["unlocked_minutes"] != 10 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, e := range got.Events {
		want := notify.DefaultEnabled(e.Type) && e.Type != notify.TypeWindowOpen
		if e.Enabled != want || e.DefaultEnabled == nil || *e.DefaultEnabled != notify.DefaultEnabled(e.Type) {
			t.Errorf("%s enabled=%v", e.Type, e.Enabled)
		}
	}
	// A type that starts off can be switched on, and back.
	w = ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{"events":[{"type":"charge_started","enabled":true}]}`)
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	for _, e := range got.Events {
		if e.Type == notify.TypeChargeStarted && !e.Enabled {
			t.Error("charge_started not switched on")
		}
	}
	if got.ParamDefs == nil || len(*got.ParamDefs) != len(notify.ParamDefs) || paramLabel(*got.ParamDefs, "unlocked_minutes") != "Kilitsiz kalma süresi" ||
		got.Params["mqtt_lost_minutes"] != 15 || got.Events[0].Label == nil || got.Events[0].DefaultEnabled == nil {
		t.Errorf("definitions: %s", w.Body)
	}
	for in, want := range map[string]string{"Europe/Istanbul": "Europe/Istanbul", "Mars/Olympus": "", "Local": ""} {
		w := ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{"timezone":"`+in+`"}`)
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != 200 || got.Timezone == nil || *got.Timezone != want {
			t.Errorf("timezone %s: %d %s", in, w.Code, w.Body)
		}
	}
	// An older app may still send units (feature notify_units); the save succeeds,
	// the units are ignored and none come back: notifications follow TeslaMate.
	for _, body := range []string{`{"units":{"pressure":"psi","length":"mi"}}`, `{"units":{"length":"","temperature":"kelvin"}}`} {
		w := ncall(t, s.UpdateNotificationSettings, http.MethodPut, body)
		var got api.NotificationSettings
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != 200 || got.Units != nil {
			t.Errorf("units %s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{"params":{"unlocked_minutes":2.5}}`); w.Code != 400 {
		t.Errorf("fractional minutes: %d", w.Code)
	}
	if w := ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{"params":{"drain_percent":0}}`); w.Code != 400 {
		t.Errorf("zero threshold: %d", w.Code)
	}
	if w := ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{}`, auth.ScopeRead); w.Code != 403 {
		t.Errorf("read-only key: %d", w.Code)
	}
}

func TestNotificationChannelSecrets(t *testing.T) {
	s, ms := notifyServer(t, false)
	w := ncall(t, s.CreateNotificationChannel, http.MethodPost, `{"kind":"telegram","name":"Me","config":{"bot_token":"1:secret","chat_id":"42"}}`)
	var c api.NotificationChannel
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	if w.Code != 201 || strings.Contains(w.Body.String(), "1:secret") || c.Config["chat_id"] != "42" || len(c.SecretsSet) != 1 || !c.Enabled {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// Updating without the secret keeps it.
	upd := func(body string) *httptest.ResponseRecorder {
		return ncall(t, func(w http.ResponseWriter, r *http.Request) { s.UpdateNotificationChannel(w, r, c.Id) }, http.MethodPut, body)
	}
	if w := upd(`{"config":{"chat_id":"43","bot_token":""}}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	stored, _ := ms.Channel(context.Background(), c.Id)
	if stored.Config["bot_token"] != "1:secret" || stored.Config["chat_id"] != "43" {
		t.Fatalf("%v", stored.Config)
	}
	// A required secret cannot be cleared.
	if w := upd(`{"clear_secrets":["bot_token"]}`); w.Code != 400 {
		t.Errorf("clearing a required secret: %d", w.Code)
	}
	// Older apps still send a type list: accepted, even with unknown types, and ignored.
	if w := upd(`{"events":["charge_finished","nope"]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"events":[]`) {
		t.Errorf("events on update: %d %s", w.Code, w.Body)
	}
	if w := ncall(t, s.CreateNotificationChannel, http.MethodPost, `{"kind":"ntfy","name":"n","config":{"url":"https://ntfy.sh/a"},"events":["nope"]}`); w.Code != 201 || !strings.Contains(w.Body.String(), `"events":[]`) {
		t.Errorf("events on create: %d %s", w.Code, w.Body)
	}
	if w := ncall(t, s.CreateNotificationChannel, http.MethodPost, `{"kind":"carrier_pigeon","name":"x","config":{}}`); w.Code != 400 {
		t.Errorf("unknown kind: %d", w.Code)
	}
	del := ncall(t, func(w http.ResponseWriter, r *http.Request) { s.DeleteNotificationChannel(w, r, c.Id) }, http.MethodDelete, "")
	again := ncall(t, func(w http.ResponseWriter, r *http.Request) { s.DeleteNotificationChannel(w, r, c.Id) }, http.MethodDelete, "")
	if del.Code != 204 || again.Code != 404 {
		t.Errorf("delete %d, again %d", del.Code, again.Code)
	}
}

func TestNotificationChannelTest(t *testing.T) {
	s, _ := notifyServer(t, false)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer hook.Close()
	w := ncall(t, s.CreateNotificationChannel, http.MethodPost, `{"kind":"webhook","name":"Hook","config":{"url":"`+hook.URL+`"}}`)
	var c api.NotificationChannel
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	w = ncall(t, func(w http.ResponseWriter, r *http.Request) { s.TestNotificationChannel(w, r, c.Id) }, http.MethodPost, "")
	var res api.NotificationTestResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if w.Code != 200 || res.Ok || res.Error == nil || !strings.Contains(*res.Error, "500") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = ncall(t, s.ListNotificationChannels, http.MethodGet, "")
	if !strings.Contains(w.Body.String(), `"last_error"`) {
		t.Errorf("last_error not listed: %s", w.Body)
	}
}

func TestNotificationChannelDraftTest(t *testing.T) {
	s, ms := notifyServer(t, false)
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		if r.URL.Path == "/bad" {
			w.WriteHeader(500)
		}
	}))
	defer hook.Close()
	draft := func(body string) (*httptest.ResponseRecorder, api.NotificationTestResult) {
		w := ncall(t, s.TestNotificationChannelDraft, http.MethodPost, body)
		var res api.NotificationTestResult
		_ = json.Unmarshal(w.Body.Bytes(), &res)
		return w, res
	}

	// Unsaved settings are sent as they are, and nothing is stored.
	if w, res := draft(`{"kind":"webhook","config":{"url":"` + hook.URL + `/good"}}`); w.Code != 200 || !res.Ok {
		t.Fatalf("good: %d %s", w.Code, w.Body)
	}
	if w, res := draft(`{"kind":"webhook","config":{"url":"` + hook.URL + `/bad"}}`); w.Code != 200 || res.Ok || res.Error == nil {
		t.Fatalf("bad: %d %s", w.Code, w.Body)
	}
	if cs, _ := ms.Channels(context.Background()); len(cs) != 0 {
		t.Fatalf("draft test stored channels: %v", cs)
	}
	if w, _ := draft(`{"kind":"webhook","config":{}}`); w.Code != 400 {
		t.Errorf("missing url: %d", w.Code)
	}
	if w := ncall(t, s.TestNotificationChannelDraft, http.MethodPost, `{"kind":"webhook","config":{"url":"`+hook.URL+`"}}`, auth.ScopeRead); w.Code != 403 {
		t.Errorf("read-only key: %d", w.Code)
	}

	// With channel_id, an empty secret comes from the saved channel and the new values are tried.
	w := ncall(t, s.CreateNotificationChannel, http.MethodPost, `{"kind":"webhook","name":"Hook","config":{"url":"`+hook.URL+`/bad"}}`)
	var c api.NotificationChannel
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	if w, res := draft(`{"kind":"webhook","channel_id":` + itoa(c.Id) + `,"config":{"url":"` + hook.URL + `/good"}}`); w.Code != 200 || !res.Ok {
		t.Fatalf("saved channel, new url: %d %s", w.Code, w.Body)
	}
	stored, _ := ms.Channel(context.Background(), c.Id)
	if stored.LastError != nil || stored.Config["url"] != hook.URL+"/bad" {
		t.Errorf("draft test changed the saved channel: %+v", stored)
	}
	if w, _ := draft(`{"kind":"ntfy","channel_id":` + itoa(c.Id) + `,"config":{"topic":"x"}}`); w.Code != 400 {
		t.Errorf("other kind: %d", w.Code)
	}
	if w, _ := draft(`{"kind":"webhook","channel_id":999,"config":{"url":"` + hook.URL + `"}}`); w.Code != 404 {
		t.Errorf("unknown channel: %d", w.Code)
	}
}

func itoa(n int32) string { return strconv.Itoa(int(n)) }

func TestRegisterNotificationDevice(t *testing.T) {
	s, _ := notifyServer(t, false)
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	pub := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	body := `{"device_handle":"dh_1","public_key":"` + pub + `","platform":"ios","name":"iPhone"}`
	if w := ncall(t, s.RegisterNotificationDevice, http.MethodPost, body); w.Code != 409 {
		t.Fatalf("relay off: %d", w.Code)
	}
	s, _ = notifyServer(t, true)
	if w := ncall(t, s.RegisterNotificationDevice, http.MethodPost, `{"device_handle":"dh_1","public_key":"short","platform":"ios"}`); w.Code != 400 {
		t.Errorf("bad key: %d", w.Code)
	}
	w := ncall(t, s.RegisterNotificationDevice, http.MethodPost, body)
	var reg api.NotificationDeviceRegistration
	_ = json.Unmarshal(w.Body.Bytes(), &reg)
	if w.Code != 201 || reg.ServerId != s.Notify.Relay.ServerID || reg.Device.DeviceHandle != "dh_1" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	p, sig, _ := strings.Cut(reg.LinkToken, ".")
	sb, _ := base64.RawURLEncoding.DecodeString(sig)
	if !ed25519.Verify(s.Notify.Relay.Key.Public().(ed25519.PublicKey), []byte("tesymate-link-v1."+p), sb) {
		t.Error("link token does not verify")
	}
	if reg.Device.Capabilities == nil || len(*reg.Device.Capabilities) != 0 {
		t.Errorf("older app: capabilities %v", reg.Device.Capabilities)
	}
	// A newer app declares what it handles; duplicates and blanks are dropped.
	body2 := `{"device_handle":"dh_1","public_key":"` + pub + `","platform":"android","capabilities":["live_session","live_session"," ",""]}`
	w = ncall(t, s.RegisterNotificationDevice, http.MethodPost, body2)
	_ = json.Unmarshal(w.Body.Bytes(), &reg)
	if w.Code != 201 || reg.Device.Capabilities == nil || strings.Join(*reg.Device.Capabilities, ",") != "live_session" {
		t.Errorf("capabilities: %d %s", w.Code, w.Body)
	}
	w = ncall(t, s.GetNotificationSettings, http.MethodGet, "")
	if !strings.Contains(w.Body.String(), reg.ServerId) {
		t.Errorf("server_id missing once paired: %s", w.Body)
	}
	w = ncall(t, s.ListNotificationDevices, http.MethodGet, "")
	if !strings.Contains(w.Body.String(), `"dh_1"`) || strings.Contains(w.Body.String(), pub) {
		t.Errorf("list: %s", w.Body)
	}
	del := ncall(t, func(w http.ResponseWriter, r *http.Request) { s.DeleteNotificationDevice(w, r, "dh_1") }, http.MethodDelete, "")
	if del.Code != 204 {
		t.Errorf("delete: %d", del.Code)
	}
}

func paramLabel(defs []api.NotificationParamDef, key string) string {
	for _, d := range defs {
		if d.Key == key {
			return d.Label
		}
	}
	return ""
}

func TestNotificationCarSettings(t *testing.T) {
	s, ms := notifyServer(t, false)
	car := func(method, body string) (int, api.NotificationCarSettings) {
		t.Helper()
		var w *httptest.ResponseRecorder
		switch method {
		case http.MethodGet:
			w = ncall(t, func(w http.ResponseWriter, r *http.Request) { s.GetNotificationCarSettings(w, r, 2) }, method, body)
		case http.MethodPut:
			w = ncall(t, func(w http.ResponseWriter, r *http.Request) { s.UpdateNotificationCarSettings(w, r, 2) }, method, body)
		default:
			w = ncall(t, func(w http.ResponseWriter, r *http.Request) { s.ResetNotificationCarSettings(w, r, 2) }, method, body)
		}
		var got api.NotificationCarSettings
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		return w.Code, got
	}
	enabled := func(got api.NotificationCarSettings, typ string) bool {
		for _, e := range got.Events {
			if e.Type == typ {
				return e.Enabled
			}
		}
		t.Fatalf("%s not listed", typ)
		return false
	}

	// General settings first: weekly summary on, on Tuesday.
	_ = ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{"events":[{"type":"weekly_summary","enabled":true}],"params":{"weekly_summary_day":2}}`)

	code, got := car(http.MethodGet, "")
	if code != 200 || got.Custom || got.CarId != 2 || !enabled(got, notify.TypeWeeklySummary) || got.Params["weekly_summary_day"] != 2 {
		t.Fatalf("follows general: %d %+v", code, got)
	}
	for _, e := range got.Events {
		if !notify.PerCar(e.Type) {
			t.Errorf("server-wide type listed: %s", e.Type)
		}
	}
	if _, ok := got.Params["mqtt_lost_minutes"]; ok {
		t.Error("server-wide threshold listed")
	}

	// The car's own: weekly summary off, live session off, Monday; server-wide parts ignored.
	code, got = car(http.MethodPut, `{"events":[{"type":"weekly_summary","enabled":false},{"type":"live_session","enabled":false},{"type":"mqtt_lost","enabled":false},{"type":"from_the_future","enabled":true}],"params":{"weekly_summary_day":1,"mqtt_lost_minutes":60}}`)
	if code != 200 || !got.Custom || enabled(got, notify.TypeWeeklySummary) || enabled(got, notify.TypeLiveSession) || got.Params["weekly_summary_day"] != 1 {
		t.Fatalf("own: %d %+v", code, got)
	}
	st, _ := ms.Settings(context.Background())
	if st.ForCar(2).Enabled(notify.TypeMQTTLost) != true || st.Params.Get("mqtt_lost_minutes") != 15 {
		t.Error("server-wide settings changed through a car")
	}
	if !st.ForCar(1).Enabled(notify.TypeWeeklySummary) || st.ForCar(1).Params.Get("weekly_summary_day") != 2 {
		t.Error("another car lost the general settings")
	}

	// The general list shows the car as custom and marks per-car types.
	w := ncall(t, s.GetNotificationSettings, http.MethodGet, "")
	var all api.NotificationSettings
	_ = json.Unmarshal(w.Body.Bytes(), &all)
	if all.CustomCars == nil || len(*all.CustomCars) != 1 || (*all.CustomCars)[0] != 2 {
		t.Errorf("custom_cars: %v", all.CustomCars)
	}
	for _, e := range all.Events {
		if e.PerCar == nil || *e.PerCar != notify.PerCar(e.Type) {
			t.Errorf("per_car of %s", e.Type)
		}
	}

	// A general change no longer reaches the custom car.
	_ = ncall(t, s.UpdateNotificationSettings, http.MethodPut, `{"params":{"weekly_summary_day":5}}`)
	if _, got = car(http.MethodGet, ""); got.Params["weekly_summary_day"] != 1 {
		t.Errorf("custom car took a general change: %v", got.Params["weekly_summary_day"])
	}

	if code, _ = car(http.MethodPut, `{"params":{"weekly_summary_day":9}}`); code != 400 {
		t.Errorf("out of range answered %d", code)
	}
	w = ncall(t, func(w http.ResponseWriter, r *http.Request) { s.UpdateNotificationCarSettings(w, r, 2) }, http.MethodPut, `{}`, auth.ScopeRead)
	if w.Code != http.StatusForbidden {
		t.Errorf("read-only key answered %d", w.Code)
	}

	// Reset: the car follows the general settings again.
	if code, _ = car(http.MethodDelete, ""); code != http.StatusNoContent {
		t.Fatalf("reset answered %d", code)
	}
	if _, got = car(http.MethodGet, ""); got.Custom || got.Params["weekly_summary_day"] != 5 || !enabled(got, notify.TypeWeeklySummary) {
		t.Errorf("after reset: %+v", got)
	}
}
