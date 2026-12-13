package view

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/update"
)

func TestSelfUpdateDefaultsAndChecks(t *testing.T) {
	cfg, err := Parse([]byte(`{"projectUrl":"https://github.com/example-org/scheduler","selfUpdate":{"auto":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.SelfUpdate; *u != (SelfUpdate{Updater: "updater", Auto: true, Follow: update.FollowReleases, Repo: "example-org/scheduler", IntervalMinutes: 15}) {
		t.Fatalf("defaults: %+v", u)
	}
	for in, want := range map[string]string{
		`{"follow":"nightly"}`:                           "selfUpdate.follow",
		`{"repo":"not a repo"}`:                          "selfUpdate.repo",
		`{"updater":"Up Dater"}`:                         "selfUpdate.updater",
		`{"intervalMinutes":-3}`:                         "selfUpdate.intervalMinutes",
		`{"follow":"main","repo":"example-org/x","x":1}`: "unknown field",
	} {
		if _, err := Parse([]byte(`{"selfUpdate":` + in + `}`)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
}

func servicesReport(t *testing.T, h http.Handler, token string, rep update.StackReport) (int, update.StackOrder) {
	t.Helper()
	b, _ := json.Marshal(rep)
	req := httptest.NewRequest("POST", ServicesReportPath, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var o update.StackOrder
	_ = json.NewDecoder(rec.Body).Decode(&o)
	return rec.Code, o
}

func TestTheUpdaterReportsAndTakesRequests(t *testing.T) {
	cfg, err := Parse([]byte(`{"updates":true,"coordinator":{},"selfUpdate":{"follow":"main","repo":"example-org/scheduler","nodes":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(cfg, "secret")
	c := &clock{time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)}
	r.now = c.now
	r.Meta = Meta{Version: "aaa1111"}
	h := Handler(r, r, r, r.Meta)
	page := func() int {
		req := httptest.NewRequest("POST", "/api/services/update", nil)
		req.Header.Set("X-Requested-By", "overview")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := page(); code != http.StatusConflict {
		t.Fatalf("a request before the updater reported: %d", code)
	}
	// A node's token may not report the services.
	if code, _ := servicesReport(t, h, HostToken("secret", "build-1"), update.StackReport{}); code != http.StatusForbidden {
		t.Fatalf("a node reported the services: %d", code)
	}
	if code, _ := servicesReport(t, h, "updater.nope", update.StackReport{}); code != http.StatusUnauthorized {
		t.Fatalf("a wrong token: %d", code)
	}
	newer := &update.Available{Version: "bbb2222", Commit: "bbb2222full", Checks: update.ChecksPassed}
	rep := update.StackReport{Version: "aaa1111", Services: []update.Service{{Name: "view", Image: "ghcr.io/example-org/view:main", Version: "aaa1111"}},
		Available: newer, Update: update.Status{Compared: &update.Comparison{Version: "bbb2222", Newer: true}}}
	code, o := servicesReport(t, h, HostToken("secret", "updater"), rep)
	if code != http.StatusOK || o != (update.StackOrder{Follow: "main", Repo: "example-org/scheduler", IntervalMinutes: 15}) {
		t.Fatalf("answer %d %+v", code, o)
	}
	sv := r.Overview().Services
	if sv.Updater == nil || !sv.Updater.Newer || sv.Updater.Status != HostOK || sv.Updater.Follow != "main" || sv.Coordinator == nil {
		t.Fatalf("services %+v", sv)
	}

	if code := page(); code != http.StatusAccepted {
		t.Fatalf("press: %d", code)
	}
	if !r.Overview().Services.Updater.UpdateRequested {
		t.Fatal("the request does not show")
	}
	_, o = servicesReport(t, h, HostToken("secret", "updater"), rep)
	if o.Request == "" {
		t.Fatal("the updater did not get the request")
	}
	rep.Update.Request = o.Request
	if _, o2 := servicesReport(t, h, HostToken("secret", "updater"), rep); o2.Request != "" {
		t.Fatalf("the request stays after the updater took it: %+v", o2)
	}

	// The nodes follow by themselves (selfUpdate.nodes).
	if o := order(t, h, state("build-1", config.LifetimePermanent, 1)); !o.Auto || o.Version != "aaa1111" {
		t.Fatalf("node order %+v", o)
	}

	// An updater that falls silent shows as lost.
	c.t = c.t.Add(5 * time.Minute)
	if st := r.Overview().Services.Updater.Status; st != HostLost {
		t.Fatalf("silent updater: %s", st)
	}
}

func TestWithoutSelfUpdateThereIsNoUpdaterEndpoint(t *testing.T) {
	r, _ := newRegistry(t)
	h := Handler(r, r, r, r.Meta)
	if code, _ := servicesReport(t, h, HostToken("secret", "updater"), update.StackReport{}); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("report without selfUpdate: %d", code)
	}
	if o := order(t, h, state("build-1", config.LifetimePermanent, 1)); o.Auto {
		t.Fatal("nodes follow without selfUpdate.nodes")
	}
	if sv := r.Overview().Services; sv == nil || sv.Coordinator != nil || sv.Updater != nil {
		t.Fatalf("services %+v", sv)
	}
}

func TestTheOverviewAsksTheCoordinatorForItsBuild(t *testing.T) {
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if down.Load() || req.URL.Path != CoordinatorVersionPath {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(VersionAnswer{Version: "0ld0000"})
	}))
	defer srv.Close()
	cfg, _ := Parse([]byte(`{"coordinator":{}}`))
	r := NewRegistry(cfg, "secret")
	r.Meta = Meta{Version: "aaa1111"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.WatchCoordinator(ctx, srv.URL, 5*time.Millisecond); close(done) }()
	wait := func(ok func(*ServiceVersion) bool) {
		t.Helper()
		for range 200 {
			if c := r.Overview().Services.Coordinator; c != nil && ok(c) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("coordinator %+v", r.Overview().Services.Coordinator)
	}
	wait(func(c *ServiceVersion) bool {
		return c.Version == "0ld0000" && c.Differs && c.Reachable != nil && *c.Reachable
	})
	down.Store(true)
	wait(func(c *ServiceVersion) bool { return c.Reachable != nil && !*c.Reachable && c.Version == "0ld0000" })
	cancel()
	<-done
}

func TestSelfUpdateWarnsOnlyWhenItUpdatesByItself(t *testing.T) {
	for u, want := range map[*SelfUpdate]string{
		nil:                         "",
		{Follow: update.FollowMain}: "",
		{Auto: true, Follow: update.FollowReleases}: "every release",
		{Nodes: true, Follow: update.FollowMain}:    "every merge to main",
	} {
		if got := SelfUpdateWarning(u); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%+v: %q, want %q", u, got, want)
		}
	}
}
