package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Channel kinds. The owner's server talks to these services directly; nothing passes
// through Tesymate infrastructure, which is why this is the notification path for guests.
const (
	KindNtfy     = "ntfy"     // ntfy topic URL; also any UnifiedPush endpoint served by ntfy
	KindTelegram = "telegram" // a Telegram bot the owner created
	KindPushover = "pushover"
	KindWebhook  = "webhook" // generic JSON POST, optionally HMAC-signed
	KindDiscord  = "discord" // a Discord channel's incoming webhook
	KindSlack    = "slack"   // a Slack incoming webhook; Mattermost and Rocket.Chat accept the same body
)

// Kinds lists the supported channel kinds. Older apps hide kinds they do not know (rule #1).
var Kinds = []string{KindNtfy, KindTelegram, KindPushover, KindWebhook, KindDiscord, KindSlack}

// Channel is one configured destination.
type Channel struct {
	ID      int32
	Kind    string
	Name    string
	Enabled bool
	// Config holds the kind's settings (see channelFields). Secret values are never returned by
	// the API; it reports which secrets are set instead.
	Config map[string]string
	// A channel gets every type switched on in the settings; there is no per-channel type list.
	LastSuccessAt *time.Time
	LastError     *string
	LastErrorAt   *time.Time
}

// Field describes one setting of a channel kind.
type Field struct {
	Name     string
	Required bool
	Secret   bool
}

var channelFields = map[string][]Field{
	KindNtfy:     {{"url", true, false}, {"token", false, true}, {"priority", false, false}},
	KindTelegram: {{"bot_token", true, true}, {"chat_id", true, false}},
	KindPushover: {{"app_token", true, true}, {"user_key", true, true}, {"device", false, false}},
	KindWebhook:  {{"url", true, false}, {"secret", false, true}},
	// Anyone holding a Discord or Slack webhook URL can post to that channel, so it is a secret.
	KindDiscord: {{"webhook_url", true, true}},
	KindSlack:   {{"webhook_url", true, true}},
}

// Fields lists the settings of a kind.
func Fields(kind string) []Field { return channelFields[kind] }

// SecretFields lists the secret setting names of a kind.
func SecretFields(kind string) []string {
	var out []string
	for _, f := range channelFields[kind] {
		if f.Secret {
			out = append(out, f.Name)
		}
	}
	return out
}

// ValidateChannel checks a channel before it is saved and drops settings the kind does not use.
func ValidateChannel(c *Channel) error {
	fields, ok := channelFields[c.Kind]
	if !ok {
		return fmt.Errorf("kind must be one of %s", strings.Join(Kinds, ", "))
	}
	if n := len([]rune(strings.TrimSpace(c.Name))); n == 0 || n > 60 {
		return errors.New("name must be 1 to 60 characters")
	}
	clean := map[string]string{}
	for _, f := range fields {
		v := strings.TrimSpace(c.Config[f.Name])
		if v == "" {
			if f.Required {
				return fmt.Errorf("config.%s is required for %s", f.Name, c.Kind)
			}
			continue
		}
		clean[f.Name] = v
	}
	for _, k := range []string{"url", "webhook_url"} {
		if v, ok := clean[k]; ok {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return fmt.Errorf("config.%s must be an http or https URL", k)
			}
		}
	}
	if p, ok := clean["priority"]; ok {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 5 {
			return errors.New("config.priority must be 1 to 5")
		}
	}
	c.Config = clean
	return nil
}

// Sender delivers messages to channels. Base URLs are fields so tests can point them at a
// local server.
type Sender struct {
	Client      *http.Client
	TelegramURL string // default https://api.telegram.org
	PushoverURL string // default https://api.pushover.net/1/messages.json
	UserAgent   string
}

// WebhookPayload is the JSON body of webhook deliveries (documented in docs/notifications.md).
type WebhookPayload struct {
	Type  string         `json:"type"`
	CarID *int32         `json:"car_id,omitempty"`
	Car   string         `json:"car,omitempty"`
	Time  time.Time      `json:"time"`
	Title string         `json:"title"`
	Body  string         `json:"body"`
	Data  map[string]any `json:"data,omitempty"`
}

// Send delivers one message to one channel.
func (s *Sender) Send(ctx context.Context, c Channel, ev Event, carName string, m Message) error {
	cfg := c.Config
	switch c.Kind {
	case KindNtfy:
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg["url"], strings.NewReader(m.Body))
		if err != nil {
			return err
		}
		// ntfy reads headers as ISO-8859-1; RFC 2047 encoding keeps "ş" and "ğ" intact.
		req.Header.Set("Title", mimeWord(m.Title))
		req.Header.Set("Tags", "car")
		if p := cfg["priority"]; p != "" {
			req.Header.Set("Priority", p)
		}
		if tok := cfg["token"]; tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		return s.do(req)
	case KindTelegram:
		base := s.TelegramURL
		if base == "" {
			base = "https://api.telegram.org"
		}
		body, _ := json.Marshal(map[string]any{
			"chat_id":    cfg["chat_id"],
			"text":       "<b>" + htmlEscape(m.Title) + "</b>\n" + htmlEscape(m.Body),
			"parse_mode": "HTML",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			base+"/bot"+cfg["bot_token"]+"/sendMessage", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		return s.do(req)
	case KindPushover:
		u := s.PushoverURL
		if u == "" {
			u = "https://api.pushover.net/1/messages.json"
		}
		form := url.Values{"token": {cfg["app_token"]}, "user": {cfg["user_key"]}, "title": {m.Title}, "message": {m.Body}}
		if d := cfg["device"]; d != "" {
			form.Set("device", d)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return s.do(req)
	case KindWebhook:
		p := WebhookPayload{Type: ev.Type, Car: carName, Time: ev.Time.UTC(), Title: m.Title, Body: m.Body, Data: ev.Data}
		if ev.CarID != 0 {
			id := ev.CarID
			p.CarID = &id
		}
		body, _ := json.Marshal(p)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg["url"], bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if sec := cfg["secret"]; sec != "" {
			req.Header.Set("X-Tesymate-Signature", "sha256="+WebhookSignature(sec, body))
		}
		return s.do(req)
	case KindDiscord:
		// An embed shows the title in bold above the text. No mentions: a car name or message text
		// containing @everyone must not ping the whole server.
		body, _ := json.Marshal(map[string]any{
			"username":         "Tesymate",
			"embeds":           []map[string]any{{"title": truncateText(m.Title, 256), "description": truncateText(m.Body, 4096)}},
			"allowed_mentions": map[string]any{"parse": []string{}},
		})
		return s.postJSON(ctx, cfg["webhook_url"], body)
	case KindSlack:
		// Slack's mrkdwn: *bold*; &, < and > are escaped so text cannot form <!channel> mentions or links.
		body, _ := json.Marshal(map[string]any{"text": "*" + slackEscape(m.Title) + "*\n" + slackEscape(m.Body)})
		return s.postJSON(ctx, cfg["webhook_url"], body)
	}
	return fmt.Errorf("unknown channel kind %q", c.Kind)
}

func (s *Sender) postJSON(ctx context.Context, u string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		// The parse error would quote the URL, and with it the webhook's token.
		return errors.New("the webhook URL is not valid")
	}
	req.Header.Set("Content-Type", "application/json")
	return s.do(req)
}

func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// WebhookSignature is the hex HMAC-SHA256 of the body with the channel secret.
func WebhookSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Sender) do(req *http.Request) error {
	c := s.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	if s.UserAgent != "" {
		req.Header.Set("User-Agent", s.UserAgent)
	}
	resp, err := c.Do(req)
	if err != nil {
		return redact(err, req)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s answered %d: %s", req.URL.Host, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) //nolint:errcheck
	return nil
}

// redact keeps the Telegram bot token, which sits in the URL path, out of stored errors.
func redact(err error, req *http.Request) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", req.URL.Host, ue.Err)
	}
	return err
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// mimeWord encodes a header value as an RFC 2047 encoded word when it is not plain ASCII.
func mimeWord(s string) string { return mime.BEncoding.Encode("UTF-8", s) }
