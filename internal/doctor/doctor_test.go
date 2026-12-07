package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tesymate/tesymate-server/internal/store"
)

func TestCheckPublicURL(t *testing.T) {
	cases := []struct {
		in   string
		want Status
		hint string
	}{
		{"", Warn, "Set PUBLIC_URL"},
		{"tesymate.example.com", Fail, "https://tesymate.example.com"},
		{"https://tesymate.example.com", OK, ""},
		{"https://tesymate.example.com/", OK, ""},
		{"https://tesymate.example.com/v1", Fail, "Drop the path"},
		{"https://tesymate.example.com/v1/server", Fail, "Drop the path"},
		{"ftp://tesymate.example.com", Fail, ""},
		{"http://localhost:8080", Warn, "cannot reach localhost"},
		{"http://127.0.0.1:8080", Warn, "cannot reach"},
		{"http://192.168.1.10:8080", Warn, "remote-access"},
		{"http://tesymate.example.com", Warn, "https"},
	}
	for _, c := range cases {
		rs := CheckPublicURL(c.in)
		got := rs[0].Status
		for _, r := range rs {
			if r.Status == Fail {
				got = Fail
			}
		}
		if got != c.want {
			t.Errorf("%q: status %s, want %s (%+v)", c.in, got, c.want, rs)
		}
		if c.hint != "" && !strings.Contains(rs[0].Hint, c.hint) {
			t.Errorf("%q: hint %q lacks %q", c.in, rs[0].Hint, c.hint)
		}
	}
}

func TestTeslaMateResult(t *testing.T) {
	if r := TeslaMateResult(store.MinSchemaVersion - 1); r.Status != Fail {
		t.Errorf("older: %+v", r)
	}
	if r := TeslaMateResult(store.MaxTestedSchemaVers + 1); r.Status != Warn {
		t.Errorf("newer: %+v", r)
	}
	r := TeslaMateResult(store.MaxTestedSchemaVers)
	if r.Status != OK || !strings.Contains(r.Message, "TeslaMate 4.5.0") {
		t.Errorf("supported: %+v", r)
	}
}

func TestMigrationsResult(t *testing.T) {
	for _, c := range []struct {
		exists          bool
		applied, latest int
		err             error
		want            Status
	}{
		{true, 5, 5, nil, OK},
		{true, 4, 5, nil, Warn},
		{true, 6, 5, nil, Warn},
		{false, 0, 5, nil, Warn},
		{true, 0, 5, errors.New("permission denied"), Fail},
	} {
		if r := MigrationsResult(c.exists, c.applied, c.latest, c.err); r.Status != c.want {
			t.Errorf("%+v: got %+v", c, r)
		}
	}
}

func TestMQTTResult(t *testing.T) {
	if r := MQTTResult("m:1883", "t", errors.New("not Authorized"), 0); r.Status != Fail || !strings.Contains(r.Hint, "MQTT_USERNAME") {
		t.Errorf("auth: %+v", r)
	}
	if r := MQTTResult("m:1883", "t", nil, 0); r.Status != Warn {
		t.Errorf("silent: %+v", r)
	}
	if r := MQTTResult("m:1883", "t", nil, 12); r.Status != OK {
		t.Errorf("ok: %+v", r)
	}
}

func TestDatabaseConnectResult(t *testing.T) {
	r := DatabaseConnectResult("db:5432", errors.New("FATAL: password authentication failed for user (SQLSTATE 28P01)"))
	if r.Status != Fail || !strings.Contains(r.Hint, "DATABASE_PASS") {
		t.Errorf("%+v", r)
	}
	r = DatabaseConnectResult("db:5432", errors.New("dial tcp: lookup database: no such host"))
	if !strings.Contains(r.Hint, "service name") {
		t.Errorf("%+v", r)
	}
}

func TestReachableResult(t *testing.T) {
	if r := ReachableResult("u", 200, []byte(`{"version":"1.2.0","features":[]}`)); r.Status != OK {
		t.Errorf("%+v", r)
	}
	if r := ReachableResult("u", 401, []byte(`{"error":"unauthorized"}`)); r.Status != OK {
		t.Errorf("%+v", r)
	}
	if r := ReachableResult("u", 404, []byte(`<html>`)); r.Status != Fail {
		t.Errorf("%+v", r)
	}
	if r := ReachableResult("u", 502, nil); r.Status != Fail {
		t.Errorf("%+v", r)
	}
}

func TestOutput(t *testing.T) {
	rs := []Result{{"a", OK, "fine", ""}, {"b", Fail, "broken", "fix it"}}
	var b bytes.Buffer
	WriteText(&b, rs)
	if !strings.Contains(b.String(), "[FAIL] b") || !strings.Contains(b.String(), "fix: fix it") {
		t.Error(b.String())
	}
	b.Reset()
	if err := WriteJSON(&b, rs); err != nil {
		t.Fatal(err)
	}
	var v struct{ OK bool }
	if json.Unmarshal(b.Bytes(), &v) != nil || v.OK {
		t.Error(b.String())
	}
}
