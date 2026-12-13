package override

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/plan"
)

var now = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

func one(i int) *int { return &i }

func TestApplyLaterEntriesWinAndEndOnTime(t *testing.T) {
	f := File{Overrides: []Override{
		{ID: "defer-docs", Repos: []string{"o/docs"}, Priority: one(9), Until: now.Add(time.Hour)},
		{ID: "dist", Classes: []string{"web-e2e"}, Priority: one(1), Exclusive: true, Until: now.Add(2 * time.Hour)},
		{ID: "old", Classes: []string{"web-e2e"}, Priority: one(0), Until: now.Add(-time.Minute)},
	}}
	active := f.Active(now)
	c, ids := Apply(plan.Class{Name: "web-e2e", Priority: 5}, "o/web", "main", active)
	if c.Priority != 1 || !c.Exclusive || len(ids) != 1 || ids[0] != "dist" {
		t.Fatalf("e2e: %+v %v", c, ids)
	}
	if c, _ := Apply(plan.Class{Name: "docs", Priority: 6}, "O/DOCS", "main", active); c.Priority != 9 || c.Exclusive {
		t.Fatalf("docs: %+v", c)
	}
	if c, ids := Apply(plan.Class{Name: "web-e2e", Priority: 5}, "o/web", "main", f.Active(now.Add(3*time.Hour))); c.Priority != 5 || ids != nil {
		t.Fatalf("after the end: %+v %v", c, ids)
	}
}

func TestParseKeepsValidEntries(t *testing.T) {
	f, err := Parse([]byte(`{"overrides":[
	 {"id":"ok","classes":["a"],"priority":1,"until":"2026-11-09T15:00:00+01:00","by":"me","why":"test"},
	 {"id":"no-why","classes":["a"],"priority":1,"until":"2026-11-09T15:00:00+01:00","by":"me"},
	 {"id":"no-effect","classes":["a"],"until":"2026-11-09T15:00:00+01:00","by":"me","why":"x"},
	 {"id":"bad-repo","repos":["https://github.com/o/r"],"priority":1,"until":"2026-11-09T15:00:00+01:00","by":"me","why":"x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Overrides) != 1 || f.Overrides[0].ID != "ok" || len(f.Invalid) != 3 {
		t.Fatalf("%+v", f)
	}
	if _, err := Parse([]byte(`{`)); err == nil {
		t.Fatal("broken JSON accepted")
	}
	if f, err := Parse(nil); err != nil || len(f.Overrides) != 0 {
		t.Fatalf("empty file: %v %+v", err, f)
	}
}

func TestValidateLimitsTheDuration(t *testing.T) {
	o := Override{ID: "x", Classes: []string{"a"}, Exclusive: true, By: "me", Why: "w", Until: now.Add(8 * 24 * time.Hour)}
	if err := o.Validate(now); err == nil {
		t.Fatal("8 days accepted")
	}
	o.Until = now.Add(6 * 24 * time.Hour)
	if err := o.Validate(now); err != nil {
		t.Fatal(err)
	}
}

func TestSetReplacesAndClearRemoves(t *testing.T) {
	f := File{Overrides: []Override{
		{ID: "a", Until: now.Add(time.Hour)}, {ID: "gone", Until: now.Add(-time.Hour)},
	}}
	f = f.Set(Override{ID: "a", Until: now.Add(2 * time.Hour)}, now)
	f = f.Set(Override{ID: "b", Until: now.Add(time.Hour)}, now)
	if len(f.Overrides) != 2 || !f.Overrides[1].Until.Equal(now.Add(time.Hour)) || f.Overrides[0].Until != now.Add(2*time.Hour) {
		t.Fatalf("%+v", f.Overrides)
	}
	f, found := f.Clear("a", now)
	if !found || len(f.Overrides) != 1 || f.Overrides[0].ID != "b" {
		t.Fatalf("%v %+v", found, f.Overrides)
	}
	if _, found := f.Clear("a", now); found {
		t.Fatal("cleared twice")
	}
}

func TestRepoOf(t *testing.T) {
	for in, want := range map[string]string{"https://github.com/o/r": "o/r", "https://github.com/o/r/": "o/r", "https://github.com/o/r.git": "o/r"} {
		if got := RepoOf(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// fakeGitHub serves the contents and refs API for one file.
type fakeGitHub struct {
	mu      sync.Mutex
	branch  bool
	content []byte
	sha     string
	puts    []string
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer t" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/contents/priority.json":
		if !g.branch || g.content == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString(g.content), "sha": g.sha})
	case r.Method == "PUT" && r.URL.Path == "/repos/o/r/contents/priority.json":
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["sha"] != g.sha || b["branch"] != "priority" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		g.content, _ = base64.StdEncoding.DecodeString(b["content"])
		g.sha += "x"
		g.puts = append(g.puts, b["message"])
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/git/ref/heads/priority":
		if !g.branch {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == "GET" && r.URL.Path == "/repos/o/r":
		io.WriteString(w, `{"default_branch":"main"}`)
	case r.Method == "GET" && r.URL.Path == "/repos/o/r/git/ref/heads/main":
		io.WriteString(w, `{"object":{"sha":"abc"}}`)
	case r.Method == "POST" && r.URL.Path == "/repos/o/r/git/refs":
		g.branch = true
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestSourceCreatesTheBranchAndRefusesLostUpdates(t *testing.T) {
	g := &fakeGitHub{}
	srv := httptest.NewServer(g)
	defer srv.Close()
	src := &Source{Repo: "o/r", Branch: "priority", Path: "priority.json", Token: "t", API: srv.URL}
	ctx := context.Background()
	raw, sha, err := src.Get(ctx)
	if err != nil || raw != nil || sha != "" {
		t.Fatalf("missing branch: %q %q %v", raw, sha, err)
	}
	f := File{}.Set(Override{ID: "dist", Classes: []string{"a"}, Exclusive: true, Until: now.Add(time.Hour), By: "me", Why: "w"}, now)
	if err := src.Put(ctx, f.Marshal(), sha, "set dist"); err != nil {
		t.Fatal(err)
	}
	raw, sha2, err := src.Get(ctx)
	if err != nil || !strings.Contains(string(raw), `"dist"`) || sha2 == "" {
		t.Fatalf("%s %v", raw, err)
	}
	if err := src.Put(ctx, raw, sha, "stale"); err == nil {
		t.Fatal("stale write accepted")
	}
}

func TestPauseOfAHostOrAClass(t *testing.T) {
	now := time.Date(2026, 11, 9, 16, 0, 0, 0, time.UTC)
	host := Override{ID: "laptop-off", Hosts: []string{"laptop-1"}, Pause: true, Until: now.Add(time.Hour), By: "me", Why: "laptop needed"}
	class := Override{ID: "smoke-off", Classes: []string{"gpu-smoke"}, Hosts: []string{"main"}, Pause: true, Until: now.Add(time.Hour), By: "me", Why: "driver update"}
	for _, o := range []Override{host, class} {
		if err := o.Validate(now); err != nil {
			t.Fatalf("%s: %v", o.ID, err)
		}
	}
	active := []Override{host, class}
	cases := []struct {
		class, host string
		paused      bool
	}{
		{"gpu-check", "laptop-1", true}, {"gpu-smoke", "laptop-1", true},
		{"gpu-smoke", "main", true}, {"gpu-check", "main", false}, {"gpu-smoke", "build-2", false},
	}
	for _, c := range cases {
		got, _ := Apply(plan.Class{Name: c.class, Priority: 6}, "o/a", c.host, active)
		if got.Paused != c.paused || got.Priority != 6 {
			t.Errorf("%s on %s: paused %v, priority %d", c.class, c.host, got.Paused, got.Priority)
		}
	}
	if err := (Override{ID: "x", Hosts: []string{"a"}, Until: now.Add(time.Hour), By: "me", Why: "w"}).Validate(now); err == nil {
		t.Fatal("an override without priority, exclusive or pause is invalid")
	}
}

// A repository GitHub does not show (a typo, a token without access) must not look like "no
// overrides": GitHub answers 404 for the file in both cases.
func TestSourceTellsAWrongRepositoryFromAMissingFile(t *testing.T) {
	g := &fakeGitHub{}
	srv := httptest.NewServer(g)
	defer srv.Close()
	ctx := context.Background()

	wrong := &Source{Repo: "o/typo", Branch: "priority", Path: "priority.json", Token: "t", API: srv.URL}
	if _, _, err := wrong.Get(ctx); !errors.Is(err, ErrNoRepository) || !strings.Contains(err.Error(), "o/typo") {
		t.Fatalf("wrong repository: %v", err)
	}
	// It is asked again every time: the repository may appear (access granted later).
	if _, _, err := wrong.Get(ctx); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("wrong repository, second read: %v", err)
	}

	right := &Source{Repo: "o/r", Branch: "priority", Path: "priority.json", Token: "t", API: srv.URL}
	if raw, sha, err := right.Get(ctx); err != nil || raw != nil || sha != "" {
		t.Fatalf("repository without the file: %q %q %v", raw, sha, err)
	}
	if !right.seen.Load() {
		t.Fatal("the repository was seen, the next missing file needs no second question")
	}

	// A fault while asking for the repository is a fault, not an empty file.
	down := &Source{Repo: "o/r", Branch: "priority", Path: "priority.json", Token: "wrong", API: srv.URL}
	if _, _, err := down.Get(ctx); err == nil || errors.Is(err, ErrNoRepository) {
		t.Fatalf("unauthorized: %v", err)
	}
}

func TestPutReportsAConflictAsSuch(t *testing.T) {
	g := &fakeGitHub{branch: true, content: []byte(`{"overrides":[]}`), sha: "a"}
	srv := httptest.NewServer(g)
	defer srv.Close()
	src := &Source{Repo: "o/r", Branch: "priority", Path: "priority.json", Token: "t", API: srv.URL}
	if err := src.Put(context.Background(), []byte("{}"), "stale", "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write: %v", err)
	}
}
