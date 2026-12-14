package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/central"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/view"
)

// A machine with coordinator in its host.json hands its classes to the overview once, then follows
// the overview's configuration, and starts from its last one while the overview is away.
func TestAMachineFollowsTheOverviewsConfiguration(t *testing.T) {
	dir := t.TempDir()
	h, _ := serve(t, `{"central": {"dir": "`+filepath.Join(dir, "overview")+`"}}`, false, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"})
	overview := httptest.NewServer(h)
	defer overview.Close()
	own := []byte(`{"name": "box", "report": {"url": "` + overview.URL + `/api/report"},
	  "central": {"cacheFile": "` + filepath.Join(dir, "box", "central.json") + `"},
	  "classes": [{"name": "web", "repo": "https://github.com/example-org/web", "labels": ["x"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}]}`)
	local, err := config.Parse(own)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", view.HostToken("secret", "box"))
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	w, err := newCentralWatch(local, own, quiet)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := w.load(ctx, false)
	if err != nil || len(got.Classes) != 1 || got.Name != "box" {
		t.Fatalf("first start: %+v, %v", got, err)
	}
	store, _ := central.Open(filepath.Join(dir, "overview"))
	if doc, err := store.Host("box"); err != nil || strings.Contains(string(doc), "report") {
		t.Fatalf("taken over: %s, %v", doc, err)
	}

	// Nothing changed: the watch keeps going; a change restarts it.
	restarted := make(chan struct{})
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go w.watch(wctx, override.Every(20*time.Millisecond), nil, func() { close(restarted) })
	time.Sleep(100 * time.Millisecond)
	select {
	case <-restarted:
		t.Fatal("restarted without a change")
	default:
	}
	if err := store.PutHost("box", []byte(`{"reserveCpus": 2, "classes": [{"name": "web", "repo": "https://github.com/example-org/web", "labels": ["x"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}]}`), "test"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("no restart after a change")
	}

	// Without the overview, the machine starts with the last configuration it read.
	overview.Close()
	w2, _ := newCentralWatch(local, own, quiet)
	got, err = w2.load(ctx, false)
	if err != nil || got.ReserveCPUs != 2 {
		t.Fatalf("start from the cache: %+v, %v", got, err)
	}
	os.Remove(local.Central.CacheFile)
	if _, err := w2.load(ctx, false); err == nil {
		t.Fatal("started with neither overview nor cache")
	}
}

func TestOnlyKnownMachinesReadConfigurations(t *testing.T) {
	h, _ := serve(t, `{"central": {"dir": "`+t.TempDir()+`"}, "revoked": ["old"]}`, false, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"})
	for token, want := range map[string]int{
		"":                              http.StatusUnauthorized,
		"box.forged":                    http.StatusUnauthorized,
		view.HostToken("secret", "old"): http.StatusForbidden,
		view.HostToken("secret", "box"): http.StatusNotFound,
	} {
		if rec := request(h, "GET", view.HostConfigPath, token); rec.Code != want {
			t.Errorf("%q: %d, want %d", token, rec.Code, want)
		}
	}
	if h, _ := serve(t, `{}`, false, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"}); request(h, "GET", view.HostConfigPath, view.HostToken("secret", "box")).Code != http.StatusNotFound {
		t.Error("served without central")
	}
	if got, _ := configURL("https://o.example/runners/api/report"); got != "https://o.example/runners"+view.HostConfigPath {
		t.Errorf("config url %s", got)
	}
}
