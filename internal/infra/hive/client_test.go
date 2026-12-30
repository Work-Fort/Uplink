// SPDX-License-Identifier: Apache-2.0

package hive

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// fakeHive answers with bodies that tests set, each with an ETag of its own.
type fakeHive struct {
	mu     sync.Mutex
	bodies map[string]string
	etags  map[string]string
	asked  map[string][]string // the If-None-Match of each request
}

func (h *fakeHive) set(path, body, etag string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.bodies[path], h.etags[path] = body, etag
}

func (h *fakeHive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked[r.URL.Path] = append(h.asked[r.URL.Path], r.Header.Get("If-None-Match"))
	body, etag := h.bodies[r.URL.Path], h.etags[r.URL.Path]
	if body == "" {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(body))
}

const (
	principalsPath = "/v1/directory/principals"
	teamsPath      = "/v1/directory/teams"
	bundlesPath    = "/v1/policy/shared/bundles"
	oneAgent       = `{"principals":[{"kind":"agent","principal":"same","agent_access_state":"AGENT_ACCESS_STATE_ACTIVE"},{"kind":"user","principal":"same"}]}`
	oneTeam        = `{"teams":[{"slug":"mail","members":[{"kind":"user","principal":"same"}]}]}`
	oneBundle      = `{"bundles":[{"name":"readers","grants":[{"permission":"uplink:mailbox:read"}]}],"version":"3","max_age":"600s"}`
)

func start(t *testing.T) (*fakeHive, *Client, *time.Time) {
	t.Helper()
	h := &fakeHive{bodies: map[string]string{}, etags: map[string]string{}, asked: map[string][]string{}}
	h.set(principalsPath, oneAgent, `"p1"`)
	h.set(teamsPath, oneTeam, `"t1"`)
	h.set(bundlesPath, oneBundle, `"b1"`)
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := New(Config{URL: s.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	return h, c, &now
}

func TestAgentAccessState(t *testing.T) {
	raw, err := os.ReadFile("testdata/hive_directory_access_state.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Directories []struct {
			ID      string
			States  map[string]string
			Allowed []string
			Body    json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Directories) == 0 {
		t.Fatal("no vectors", err)
	}
	for _, d := range v.Directories {
		h, c, _ := start(t)
		h.set(principalsPath, string(d.Body), `"v"`)
		if err := c.Sync(t.Context()); err != nil {
			t.Fatalf("%s: %v", d.ID, err)
		}
		got := c.Directory()
		for id := range d.States {
			if active := got.Principals[domain.Member{Kind: domain.KindAgent, ID: id}]; active != slices.Contains(d.Allowed, id) {
				t.Errorf("%s: %s active is %v", d.ID, id, active)
			}
		}
	}
}

func TestSeparateETags(t *testing.T) {
	h, c, _ := start(t)
	if got := c.Directory(); got.Principals != nil || got.Teams != nil || got.BundlesFresh || got.Bundles != nil {
		t.Errorf("before the first answer: %+v", got)
	}
	for range 2 {
		if err := c.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	h.set(teamsPath, `{"teams":[]}`, `"t2"`)
	for range 2 {
		if err := c.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string][]string{principalsPath: {"", `"p1"`, `"p1"`, `"p1"`}, teamsPath: {"", `"t1"`, `"t1"`, `"t2"`}, bundlesPath: {"", `"b1"`, `"b1"`, `"b1"`}} {
		if !slices.Equal(h.asked[path], want) {
			t.Errorf("%s was asked with %q", path, h.asked[path])
		}
	}
	got := c.Directory()
	// A user and an agent with the same ID are two.
	if !got.Principals[domain.Member{Kind: domain.KindAgent, ID: "same"}] || got.Principals[domain.Member{Kind: domain.KindUser, ID: "same"}] {
		t.Errorf("%+v", got.Principals)
	}
	if got.Teams == nil || len(got.Teams) != 0 || !got.BundlesFresh || got.Bundles.MaxAge != 10*time.Minute {
		t.Errorf("%+v", got)
	}
}

func TestStaleness(t *testing.T) {
	h, c, now := start(t)
	if err := c.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.set(principalsPath, "", "")
	*now = now.Add(2 * time.Minute)
	if err := c.Sync(t.Context()); err == nil || !strings.Contains(err.Error(), principalsPath) {
		t.Errorf("got %v", err)
	}
	// One that fails is stale by itself.
	if got := c.Directory(); got.Principals != nil || got.Teams == nil || !got.BundlesFresh {
		t.Errorf("%+v", got)
	}
	*now = now.Add(5 * time.Minute)
	if got := c.Directory(); got.Teams != nil || !got.BundlesFresh {
		t.Errorf("after 5 minutes: %+v", got)
	}
	*now = now.Add(6 * time.Minute)
	if got := c.Directory(); got.BundlesFresh || got.Bundles == nil {
		t.Errorf("after 11 minutes: %+v", got)
	}
}

func TestUnreadableAnswersChangeNothing(t *testing.T) {
	h, c, _ := start(t)
	if err := c.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{principalsPath: `{"principals":"secret"}`, teamsPath: `{"teams":[],"team_count":4}`, bundlesPath: `[]`} {
		h.set(path, body, `"bad"`)
		if err := c.Sync(t.Context()); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if got := c.Directory(); len(got.Principals) != 2 || len(got.Teams) != 1 || len(got.Bundles.Bundles) != 1 {
		t.Errorf("%+v", got)
	}
}
