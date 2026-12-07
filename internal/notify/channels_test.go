package notify

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type captured struct {
	method, path, ctype string
	header              http.Header
	body                []byte
}

func capture(t *testing.T, status int) (*httptest.Server, *[]captured) {
	t.Helper()
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, captured{r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Clone(), b})
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":false,"description":"nope"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

var testEvent = Event{Type: TypeChargeFinished, CarID: 2, Time: time.Unix(1764028800, 0), Data: map[string]any{"battery_level": 64}}
var testMsg = Message{Title: "Şarj durdu", Body: "Şarj 64% seviyesinde durdu."}

func TestSendNtfy(t *testing.T) {
	srv, got := capture(t, 200)
	s := &Sender{}
	err := s.Send(context.Background(), Channel{Kind: KindNtfy, Config: map[string]string{"url": srv.URL + "/my-car", "token": "tk_x", "priority": "4"}}, testEvent, "", testMsg)
	if err != nil {
		t.Fatal(err)
	}
	c := (*got)[0]
	title, _ := new(mime.WordDecoder).DecodeHeader(c.header.Get("Title"))
	if c.path != "/my-car" || string(c.body) != testMsg.Body || title != testMsg.Title ||
		c.header.Get("Authorization") != "Bearer tk_x" || c.header.Get("Priority") != "4" {
		t.Fatalf("%+v title=%q", c, title)
	}
}

func TestSendTelegram(t *testing.T) {
	srv, got := capture(t, 200)
	s := &Sender{TelegramURL: srv.URL}
	err := s.Send(context.Background(), Channel{Kind: KindTelegram, Config: map[string]string{"bot_token": "123:abc", "chat_id": "42"}}, testEvent, "", Message{Title: "<T>", Body: "a & b"})
	if err != nil {
		t.Fatal(err)
	}
	c := (*got)[0]
	var body map[string]string
	_ = json.Unmarshal(c.body, &body)
	if c.path != "/bot123:abc/sendMessage" || body["chat_id"] != "42" || body["text"] != "<b>&lt;T&gt;</b>\na &amp; b" {
		t.Fatalf("%+v %v", c, body)
	}
}

func TestSendPushover(t *testing.T) {
	srv, got := capture(t, 200)
	s := &Sender{PushoverURL: srv.URL + "/1/messages.json"}
	err := s.Send(context.Background(), Channel{Kind: KindPushover, Config: map[string]string{"app_token": "a", "user_key": "u"}}, testEvent, "", testMsg)
	if err != nil {
		t.Fatal(err)
	}
	form, _ := url.ParseQuery(string((*got)[0].body))
	if form.Get("token") != "a" || form.Get("user") != "u" || form.Get("title") != testMsg.Title {
		t.Fatal(form)
	}
}

func TestSendWebhookSigned(t *testing.T) {
	srv, got := capture(t, 204)
	s := &Sender{}
	err := s.Send(context.Background(), Channel{Kind: KindWebhook, Config: map[string]string{"url": srv.URL + "/hook", "secret": "s3"}}, testEvent, "Red", testMsg)
	if err != nil {
		t.Fatal(err)
	}
	c := (*got)[0]
	if c.header.Get("X-Tesymate-Signature") != "sha256="+WebhookSignature("s3", c.body) {
		t.Fatal("bad signature")
	}
	var p WebhookPayload
	if err := json.Unmarshal(c.body, &p); err != nil || p.Type != TypeChargeFinished || p.CarID == nil || *p.CarID != 2 || p.Car != "Red" || p.Data["battery_level"] != 64.0 {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestSendErrorKeepsTokenOut(t *testing.T) {
	srv, _ := capture(t, 401)
	s := &Sender{TelegramURL: srv.URL}
	err := s.Send(context.Background(), Channel{Kind: KindTelegram, Config: map[string]string{"bot_token": "123:secret", "chat_id": "1"}}, testEvent, "", testMsg)
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	s.TelegramURL = "http://127.0.0.1:1"
	err = s.Send(context.Background(), Channel{Kind: KindTelegram, Config: map[string]string{"bot_token": "123:secret", "chat_id": "1"}}, testEvent, "", testMsg)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}
}

func TestSendDiscord(t *testing.T) {
	srv, got := capture(t, 204)
	s := &Sender{}
	err := s.Send(context.Background(), Channel{Kind: KindDiscord, Config: map[string]string{"webhook_url": srv.URL + "/api/webhooks/1/tok"}}, testEvent, "", Message{Title: "T", Body: "@everyone hi"})
	if err != nil {
		t.Fatal(err)
	}
	c := (*got)[0]
	var p struct {
		Embeds          []struct{ Title, Description string }
		AllowedMentions struct{ Parse []string } `json:"allowed_mentions"`
	}
	if err := json.Unmarshal(c.body, &p); err != nil || c.path != "/api/webhooks/1/tok" || c.ctype != "application/json" ||
		len(p.Embeds) != 1 || p.Embeds[0].Title != "T" || p.Embeds[0].Description != "@everyone hi" ||
		p.AllowedMentions.Parse == nil || len(p.AllowedMentions.Parse) != 0 {
		t.Fatalf("%v %+v %s", err, c, c.body)
	}
}

func TestSendSlack(t *testing.T) {
	srv, got := capture(t, 200)
	s := &Sender{}
	err := s.Send(context.Background(), Channel{Kind: KindSlack, Config: map[string]string{"webhook_url": srv.URL + "/services/T/B/x"}}, testEvent, "", Message{Title: "Şarj", Body: "a <!channel> & b"})
	if err != nil {
		t.Fatal(err)
	}
	var p struct{ Text string }
	_ = json.Unmarshal((*got)[0].body, &p)
	if p.Text != "*Şarj*\na &lt;!channel&gt; &amp; b" {
		t.Fatalf("%q", p.Text)
	}
}

func TestSendWebhookURLErrorKeepsTokenOut(t *testing.T) {
	srv, _ := capture(t, 404)
	s := &Sender{}
	for _, kind := range []string{KindDiscord, KindSlack} {
		for _, u := range []string{srv.URL + "/hooks/secret-token", "http://127.0.0.1:1/hooks/secret-token", "http://bad host/secret-token"} {
			err := s.Send(context.Background(), Channel{Kind: kind, Config: map[string]string{"webhook_url": u}}, testEvent, "", testMsg)
			if err == nil || strings.Contains(err.Error(), "secret-token") {
				t.Errorf("%s %s: err = %v", kind, u, err)
			}
		}
	}
}

func TestValidateChannel(t *testing.T) {
	ok := Channel{Kind: KindTelegram, Name: "Phone", Config: map[string]string{"bot_token": " 1:a ", "chat_id": "5", "junk": "x"}}
	if err := ValidateChannel(&ok); err != nil || ok.Config["bot_token"] != "1:a" || ok.Config["junk"] != "" {
		t.Fatalf("%v %v", err, ok.Config)
	}
	for _, c := range []Channel{
		{Kind: "email", Name: "x"},
		{Kind: KindNtfy, Name: "", Config: map[string]string{"url": "https://ntfy.sh/a"}},
		{Kind: KindNtfy, Name: "x", Config: map[string]string{"url": "ftp://ntfy.sh/a"}},
		{Kind: KindDiscord, Name: "x", Config: map[string]string{"webhook_url": "discord.com/api/webhooks/1/a"}},
		{Kind: KindSlack, Name: "x", Config: map[string]string{}},
		{Kind: KindNtfy, Name: "x", Config: map[string]string{"url": "https://ntfy.sh/a", "priority": "9"}},
		{Kind: KindTelegram, Name: "x", Config: map[string]string{"chat_id": "1"}},
	} {
		if err := ValidateChannel(&c); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
}
