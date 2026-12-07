package versions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ServerRepo    = "tesymate/tesymate-server"
	TeslaMateRepo = "teslamate-org/teslamate"

	checkEvery = 12 * time.Hour
	retryAfter = time.Hour
)

// errNoRelease means the repository has no public release (GitHub answers
// 404). It is an answer, not a failure, so it does not trigger the hourly retry.
var errNoRelease = errors.New("no published release")

// Release is the latest published release of a repository.
type Release struct {
	Version     string // without the leading "v"
	URL         string
	PublishedAt time.Time
	Schema      int64 // TeslaMate only: newest migration in the release, 0 if unknown
}

// Status is the result of the last lookups. A nil release has never been
// fetched successfully.
type Status struct {
	CheckedAt time.Time
	Server    *Release
	TeslaMate *Release
}

// Checker looks up the latest releases on GitHub in the background and keeps
// the last successful answer per repository. A failed lookup (offline, rate
// limited, repository not public yet) keeps the previous answer and is retried
// an hour later.
type Checker struct {
	BaseURL   string // GitHub API, overridable in tests
	Client    *http.Client
	UserAgent string
	Log       *slog.Logger

	mu     sync.RWMutex
	status Status
}

func NewChecker(userAgent string, log *slog.Logger) *Checker {
	return &Checker{
		BaseURL:   "https://api.github.com",
		Client:    &http.Client{Timeout: 15 * time.Second},
		UserAgent: userAgent,
		Log:       log,
	}
}

func (c *Checker) Status() Status {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

// Run checks right away, then every 12 hours (hourly after a failure) until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	for {
		wait := checkEvery
		if err := c.Check(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			c.Log.Debug("update check failed", "err", err)
			wait = retryAfter
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Check runs one lookup of both repositories. It returns an error if either failed.
func (c *Checker) Check(ctx context.Context) error {
	server, serr := c.latest(ctx, ServerRepo)
	tm, terr := c.latest(ctx, TeslaMateRepo)
	if terr == nil {
		tm.Schema = teslaMateSchema(tm.Version)
		if tm.Schema == 0 {
			// Newer than the built-in table: read the migrations of that tag.
			tm.Schema, _ = c.teslaMateSchema(ctx, "v"+tm.Version)
		}
	}
	c.mu.Lock()
	if serr == nil {
		c.status.Server = server
	}
	if terr == nil {
		c.status.TeslaMate = tm
	}
	if serr == nil || terr == nil {
		c.status.CheckedAt = time.Now().UTC()
	}
	c.mu.Unlock()
	if serr != nil && !errors.Is(serr, errNoRelease) {
		return fmt.Errorf("%s: %w", ServerRepo, serr)
	}
	if terr != nil && !errors.Is(terr, errNoRelease) {
		return fmt.Errorf("%s: %w", TeslaMateRepo, terr)
	}
	return nil
}

func (c *Checker) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", c.UserAgent)
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("GET %s: %w", path, errNoRelease)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Checker) latest(ctx context.Context, repo string) (*Release, error) {
	var r struct {
		TagName     string    `json:"tag_name"`
		HTMLURL     string    `json:"html_url"`
		PublishedAt time.Time `json:"published_at"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/releases/latest", &r); err != nil {
		return nil, err
	}
	if r.TagName == "" {
		return nil, fmt.Errorf("%s: release without tag", repo)
	}
	return &Release{Version: strings.TrimPrefix(r.TagName, "v"), URL: r.HTMLURL, PublishedAt: r.PublishedAt}, nil
}

// teslaMateSchema returns the newest migration in a TeslaMate tag. The
// migrations moved under elixir/ in 4.x, so both paths are tried.
func (c *Checker) teslaMateSchema(ctx context.Context, tag string) (int64, error) {
	var lastErr error
	for _, dir := range []string{"elixir/priv/repo/migrations", "priv/repo/migrations"} {
		var files []struct {
			Name string `json:"name"`
		}
		if err := c.get(ctx, "/repos/"+TeslaMateRepo+"/contents/"+dir+"?ref="+tag, &files); err != nil {
			lastErr = err
			continue
		}
		var max int64
		for _, f := range files {
			if len(f.Name) < 14 {
				continue
			}
			if v, err := strconv.ParseInt(f.Name[:14], 10, 64); err == nil && v > max {
				max = v
			}
		}
		if max > 0 {
			return max, nil
		}
	}
	return 0, lastErr
}

// ServerUpdate reports whether latest is newer than the running version.
// Development builds ("dev", a bare commit) never report an update.
func ServerUpdate(current string, latest *Release) bool {
	if latest == nil || !IsVersion(current) {
		return false
	}
	return Compare(latest.Version, current) > 0
}

// TeslaMateUpdate reports whether latest is newer than the installed TeslaMate,
// known only by its schema. When the latest release ships the same schema the
// installed one may already be it, so no update is reported.
func TeslaMateUpdate(schema int64, latest *Release) bool {
	if latest == nil {
		return false
	}
	if latest.Schema != 0 {
		return latest.Schema > schema
	}
	min, max := TeslaMateVersion(schema)
	if max == "" {
		max = min
	}
	return max != "" && Compare(latest.Version, max) > 0
}

// IsVersion reports whether v starts with a numeric "major.minor" core.
func IsVersion(v string) bool {
	core := parse(v)
	return len(core) >= 2
}

// Compare compares the numeric cores of two versions ("v1.2.3-4-gabc" is read
// as 1.2.3) and returns -1, 0 or 1. Missing parts count as 0.
func Compare(a, b string) int {
	pa, pb := parse(a), parse(b)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}

func parse(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}
