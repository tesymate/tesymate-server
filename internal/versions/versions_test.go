package versions

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCompare(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"4.5.0", "4.5.0", 0},
		{"v4.5.1", "4.5.0", 1},
		{"4.10.0", "4.9.9", 1},
		{"4.5", "4.5.0", 0},
		{"0.1.0-3-gabc123-dirty", "0.1.0", 0},
		{"1.0.0", "2.0.0", -1},
	} {
		if got := Compare(tc.a, tc.b); got != tc.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	for v, want := range map[string]bool{"dev": false, "6c87604": false, "v0.2.0": true, "0.2.0-1-gabc": true} {
		if IsVersion(v) != want {
			t.Errorf("IsVersion(%q) = %v", v, !want)
		}
	}
}

func TestReleaseTableSorted(t *testing.T) {
	for i := 1; i < len(teslaMateReleases); i++ {
		a, b := teslaMateReleases[i-1], teslaMateReleases[i]
		if Compare(a.Version, b.Version) >= 0 || a.Schema > b.Schema {
			t.Errorf("table out of order at %s → %s", a.Version, b.Version)
		}
	}
}

func TestTeslaMateVersion(t *testing.T) {
	for _, tc := range []struct {
		schema   int64
		min, max string
	}{
		{20260808090000, "4.1.0", "4.3.0"},
		{20261102130000, "4.5.0", ""},
		{20261208120000, "4.6.0", ""},
		{20250924215353, "2.2.0", ""},
		{20200101000000, "", ""},
	} {
		min, max := TeslaMateVersion(tc.schema)
		if min != tc.min || max != tc.max {
			t.Errorf("TeslaMateVersion(%d) = %q, %q; want %q, %q", tc.schema, min, max, tc.min, tc.max)
		}
	}
	if got := TeslaMateMinVersion(20250613133700); got != "2.1.0" {
		t.Errorf("TeslaMateMinVersion = %q", got)
	}
}

func TestTeslaMateUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		schema int64
		latest *Release
		want   bool
	}{
		{"no lookup yet", 20260808090000, nil, false},
		{"newer schema", 20260808090000, &Release{Version: "4.5.0", Schema: 20261102130000}, true},
		{"same schema, maybe installed", 20261102130000, &Release{Version: "4.5.1", Schema: 20261102130000}, false},
		{"schema unknown, newer than range", 20260808090000, &Release{Version: "4.4.0"}, true},
		{"schema unknown, inside range", 20260808090000, &Release{Version: "4.3.0"}, false},
	} {
		if got := TeslaMateUpdate(tc.schema, tc.latest); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
	if ServerUpdate("dev", &Release{Version: "0.2.0"}) {
		t.Error("dev build reported an update")
	}
	if !ServerUpdate("v0.1.0", &Release{Version: "0.2.0"}) {
		t.Error("v0.1.0 → 0.2.0 not reported")
	}
}

func TestCheckerKeepsLastGoodAnswer(t *testing.T) {
	serverUp := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/"+ServerRepo+"/releases/latest":
			if !serverUp {
				http.Error(w, "down", http.StatusBadGateway)
				return
			}
			io.WriteString(w, `{"tag_name":"v0.2.0","html_url":"https://example.test/s","published_at":"2026-11-01T00:00:00Z"}`)
		case r.URL.Path == "/repos/"+TeslaMateRepo+"/releases/latest":
			io.WriteString(w, `{"tag_name":"v9.0.0","html_url":"https://example.test/t"}`)
		case strings.HasPrefix(r.URL.Path, "/repos/"+TeslaMateRepo+"/contents/elixir/priv/repo/migrations"):
			if r.URL.Query().Get("ref") != "v9.0.0" {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `[{"name":"20261102130000_x.exs"},{"name":"20270101000000_y.exs"},{"name":".formatter.exs"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewChecker("test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.BaseURL = srv.URL
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := c.Status()
	if st.Server == nil || st.Server.Version != "0.2.0" || st.Server.PublishedAt.IsZero() {
		t.Fatalf("server release = %+v", st.Server)
	}
	if st.TeslaMate == nil || st.TeslaMate.Schema != 20270101000000 {
		t.Fatalf("teslamate release = %+v", st.TeslaMate)
	}

	first := st.CheckedAt
	serverUp = false
	time.Sleep(time.Millisecond)
	if err := c.Check(context.Background()); err == nil {
		t.Fatal("expected an error when one lookup fails")
	}
	st = c.Status()
	if st.Server == nil || st.Server.Version != "0.2.0" {
		t.Fatal("failed lookup dropped the previous answer")
	}

	// A repository without a public release answers 404: no answer, but no retry either.
	c2 := NewChecker("test", c.Log)
	c2.BaseURL = srv.URL + "/missing"
	if err := c2.Check(context.Background()); err != nil {
		t.Errorf("404 treated as a failure: %v", err)
	}
	if st := c2.Status(); st.Server != nil || st.TeslaMate != nil {
		t.Errorf("404 produced a release: %+v", st)
	}
	if !st.CheckedAt.After(first) {
		t.Error("partial success did not update checked_at")
	}
}
