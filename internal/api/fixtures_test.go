package api

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/actionscache"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/diskguard"
	"github.com/coolcow/arsch/internal/imagecache"
	"github.com/coolcow/arsch/internal/jobstats"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/plan"
	"github.com/coolcow/arsch/internal/update"
	"github.com/coolcow/arsch/internal/view"
)

// fixtureServices are the overview's own services: everything on v1.2.0, and v1.3.0 is out.
func fixtureServices() *view.Services {
	at := func(d time.Duration) time.Time { return clock.Add(d) }
	ptr := func(t time.Time) *time.Time { return &t }
	ok := true
	return &view.Services{
		Overview:    view.ServiceVersion{Version: "v1.2.0"},
		Coordinator: &view.ServiceVersion{Version: "v1.2.0", Reachable: &ok, Checked: ptr(at(-10 * time.Second))},
		Updater: &view.UpdaterState{StackReport: update.StackReport{Version: "v1.2.0",
			Services: []update.Service{
				{Name: "coordinator", Image: "ghcr.io/example-org/arsch-view:latest", Version: "0a1b2c3"},
				{Name: "updater", Image: "ghcr.io/example-org/arsch-updater:latest", Version: "0a1b2c3"},
				{Name: "view", Image: "ghcr.io/example-org/arsch-view:latest", Version: "0a1b2c3"},
			},
			Available: &update.Available{Version: "v1.3.0", Commit: "1b2c3d4e5f60718293a4b5c6d7e8f90123456789", Checks: update.ChecksRelease, Checked: at(-4 * time.Minute)},
			Update: update.Status{State: update.Current, Target: "v1.2.0", Message: "updated to v1.2.0", Time: ptr(at(-72 * time.Hour)),
				Compared: &update.Comparison{Version: "v1.3.0", Newer: true}}},
			LastSeen: at(-12 * time.Second), Status: view.HostOK, Follow: update.FollowReleases, Newer: true},
	}
}

// fixtureHosts is an overview with a bit of everything: a host that works under an override
// with jobs that wait for three different reasons, a temporary host that fell silent while it
// ran a job, and one that signed off.
func fixtureHosts() []view.Host {
	at := func(d time.Duration) time.Time { return clock.Add(d) }
	ptr := func(t time.Time) *time.Time { return &t }
	one, five := 1, 5
	cacheFree := int64(118e9)
	release := override.Override{ID: "release", Classes: []string{"release-build"}, Priority: &one, Exclusive: true,
		Until: at(3 * time.Hour), By: "release manager", Why: "release 2.4 goes out today"}
	job := &manager.Job{Repo: "example-org/app", Name: "build / linux", RunID: 4711, Event: "push", QueuedAt: at(-13 * time.Minute)}

	build1 := &manager.State{Time: at(-5 * time.Second), Status: manager.Status{
		Host: "build-1", Lifetime: "permanent", Version: "v1.1.0", SchedulerVersion: "0a1b2c3", Accepting: true,
		Capacity: capacity.Capacity{CPUs: 8, MemoryMB: 15900, CPUModel: "Example 8-core CPU", CPUMHz: 4700},
		Speed:    &capacity.Speed{Score: 182.4, MeasuredAt: at(-3 * time.Hour)},
		Budget:   plan.Budget{CPU: 6, MemoryMB: 9800},
		External: &plan.Budget{CPU: 1, MemoryMB: 1900},
		Used:     plan.Budget{CPU: 4, MemoryMB: 6144},
		ActionsCache: &actionscache.Stats{MaxBytes: 20e9, UsedBytes: 7_340_032_000, FreeBytes: &cacheFree, MinFreeBytes: 5e9,
			Entries: 37, Repositories: 2, Hits: 412, Misses: 58, Saves: 61, Evictions: 9},
		ImageCache: &imagecache.Stats{MaxBytes: 30e9, UsedBytes: 4_200_000_000, FreeBytes: &cacheFree, MinFreeBytes: 5e9,
			Items: 96, Hits: 880, Misses: 74, Saves: 70, Evictions: 2, ServedBytes: 51_000_000_000},
		Disk: &diskguard.Stats{Path: "/var/lib/arsch", TotalBytes: 250e9, FreeBytes: 61_200_000_000, MinFreeBytes: 25e9, TargetFreeBytes: 50e9,
			Cleanups: 1, FreedBytes: 38_900_000_000, Last: &diskguard.Cleanup{Start: at(-26 * time.Hour), End: at(-26*time.Hour + 41*time.Second),
				FreeBefore: 22_300_000_000, FreeAfter: 61_200_000_000, Reached: true, Steps: []diskguard.Step{
					{Name: diskguard.StepLeftovers, FreedBytes: 4_100_000_000}, {Name: diskguard.StepBuildCache, FreedBytes: 17_600_000_000},
					{Name: diskguard.StepImages, FreedBytes: 17_200_000_000, Removed: 6}}}},
		Classes: []manager.ClassStatus{
			{Name: "release-build", Repo: "example-org/app", Weight: 4, Priority: 1, ConfiguredPriority: &five, Exclusive: true, ActionsCache: true,
				Overrides: []string{"release"}, Assigned: 1, Runners: 1, Busy: 1,
				RunnerList: []manager.RunnerStatus{{Name: "release-build-build-1-7f3a", Started: at(-12 * time.Minute), Busy: true,
					BusySince: ptr(at(-11 * time.Minute)), Job: job,
					Usage: &manager.Usage{CPUPercent: 310, CPUs: 4, MemoryMB: 5200, MemoryLimitMB: 6144, MemoryMaxEvents: 3, Throttled: true}}}},
			{Name: "app-check", Repo: "example-org/app", Weight: 2, MemoryMB: 1536, Priority: 5, Assigned: 2, Waiting: 2, Available: 1, Expected: 1,
				WaitingSince: ptr(at(-4 * time.Minute)),
				Hold: &plan.Hold{Name: "app-check", Waiting: 2, Effective: 4, Reason: plan.ReasonExclusive, Blocker: "release-build",
					Free: plan.Budget{CPU: 2, MemoryMB: 3656}, Need: plan.Budget{CPU: 2, MemoryMB: 3072}},
				JobStats: &jobstats.Summary{Jobs: 214, Since: at(-9 * 24 * time.Hour), Failed: 6,
					WaitSeconds:     &jobstats.Spread{P50: 8, P90: 95, P95: 160, Max: 1240},
					DurationSeconds: jobstats.Spread{P50: 312, P90: 540, P95: 610, Max: 1105}, Measured: 209,
					CPUMean:  &jobstats.Spread{P50: 0.7, P90: 1.2, P95: 1.4, Max: 1.9},
					CPUMax:   &jobstats.Spread{P50: 1.6, P90: 1.9, P95: 2, Max: 2},
					MemoryMB: &jobstats.Spread{P50: 640, P90: 980, P95: 1100, Max: 1460}, OOMJobs: 1,
					Suggestion: &jobstats.Suggestion{Weight: 2, WeightWhy: "the runners use their whole limit of 2 cores; burst would let them use idle cores",
						MemoryMB: 1536, MemoryWhy: "1 of 214 jobs ran out of memory"}}},
			{Name: "docs", Repo: "example-org/docs", Weight: 1, Priority: 7, Assigned: 1, Waiting: 1, Failures: 2,
				RetryAt: ptr(at(4 * time.Minute)), WaitingSince: ptr(at(-2 * time.Minute)),
				Hold: &plan.Hold{Name: "docs", Waiting: 1, Effective: 7, Reason: manager.ReasonBackoff,
					Free: plan.Budget{CPU: 2, MemoryMB: 3656}, Need: plan.Budget{CPU: 1, MemoryMB: 1024}}},
		},
		Skipped:   map[string]string{"gpu-smoke": "needs gpu"},
		Overrides: []override.Override{release},
	},
		Events: []manager.Event{
			{Time: at(-13 * time.Minute), Kind: manager.EventOverride, Class: "release-build", Reason: "release", Result: "on"},
			{Time: at(-12 * time.Minute), Kind: manager.EventStart, Class: "release-build", Count: 1},
			{Time: at(-11 * time.Minute), Kind: manager.EventJobStart, Class: "release-build", Runner: "release-build-build-1-7f3a", Job: job},
		},
		Update: &update.Status{State: update.Current, Target: "v1.1.0", Time: ptr(at(-48 * time.Hour)),
			Compared: &update.Comparison{Version: "v1.2.0", Newer: true}},
	}

	gpu1 := &manager.State{Time: at(-10 * time.Minute), Status: manager.Status{
		Host: "gpu-1", Lifetime: "temporary", Version: "v1.2.0", SchedulerVersion: "abc1234", Accepting: true,
		Capacity: capacity.Capacity{CPUs: 16, MemoryMB: 64000, GPUs: []string{"nvidia"}},
		Budget:   plan.Budget{CPU: 12, MemoryMB: 48000},
		Used:     plan.Budget{CPU: 4, MemoryMB: 16384},
		Classes: []manager.ClassStatus{
			{Name: "gpu-smoke", Repo: "example-org/app", Weight: 4, Priority: 3, Assigned: 1, Runners: 1, Busy: 1,
				Offline:    &manager.Offline{Since: at(-20 * time.Minute), Reason: "GitHub refuses the token"},
				RunnerList: []manager.RunnerStatus{{Name: "gpu-smoke-gpu-1-19c2", Started: at(-50 * time.Minute), Busy: true}}},
		},
	}}

	laptop := &manager.State{Time: at(-2 * time.Hour), Leaving: true, Status: manager.Status{
		Host: "laptop-1", Lifetime: "temporary", Version: "v1.2.0", SchedulerVersion: "abc1234",
		Accepting: false, Until: ptr(at(6 * time.Hour)),
		Capacity: capacity.Capacity{CPUs: 4, MemoryMB: 7800},
		Budget:   plan.Budget{CPU: 2, MemoryMB: 3900},
	}}

	return []view.Host{
		{Name: "build-1", Status: view.HostOK, LastSeen: at(-5 * time.Second), State: build1},
		{Name: "gpu-1", Status: view.HostLost, LastSeen: at(-10 * time.Minute), State: gpu1},
		{Name: "laptop-1", Status: view.HostLeft, LastSeen: at(-2 * time.Hour), State: laptop},
	}
}

var rewrite = flag.Bool("update", false, "rewrite examples/mcp/testdata/api from what the API answers now")

// The MCP server in examples/mcp is a client of this API and a module of its own, so it cannot
// test against this package. It tests against recorded answers instead, and this test makes
// sure the records are what the API answers today: a change of the API that the example must
// follow shows up here.
func TestTheRecordedAnswersOfTheMCPExampleAreCurrent(t *testing.T) {
	e := setup(t, withOverrides)
	e.hosts.services = fixtureServices()
	e.gh.content = []byte(`{"overrides":[{"id":"release","classes":["release-build"],"priority":1,"exclusive":true,` +
		`"until":"2026-11-09T15:00:00Z","by":"release manager","why":"release 2.4 goes out today"}]}`)
	set := `{"repos":["example-org/docs"],"hosts":["build-1"],"pause":true,"duration":"90m","why":"docs can wait"}`
	answers := []struct {
		file string
		a    answer
	}{
		{"info.json", e.get("/api/v1", writeToken)},
		{"info-read.json", e.get("/api/v1", readToken)},
		{"hosts.json", e.get("/api/v1/hosts", readToken)},
		{"overrides.json", e.get("/api/v1/overrides", readToken)},
		// What a client sends to set an override, and what it gets back.
		{"override-set.request.json", answer{body: set}},
		{"override-set.json", e.do("PUT", "/api/v1/overrides/docs-later", writeToken, set)},
		{"error-read-only.json", e.do("PUT", "/api/v1/overrides/docs-later", readToken, set)},
		{"error-invalid.json", e.do("PUT", "/api/v1/overrides/x", writeToken, `{"duration":"1h","why":"w"}`)},
		{"error-not-found.json", e.do("DELETE", "/api/v1/overrides/nope", writeToken, "")},
		{"error-unauthorized.json", e.get("/api/v1", "laptop.0000")},
		{"services.json", e.get("/api/v1/services", readToken)},
		{"services-update.json", e.do("POST", "/api/v1/services/update", writeToken, "")},
		{"host-update.json", e.do("POST", "/api/v1/hosts/build-1/update", writeToken, "")},
		{"error-no-update.json", e.do("POST", "/api/v1/hosts/gpu-1/update", writeToken, "")},
	}
	dir := filepath.Join("..", "..", "examples", "mcp", "testdata", "api")
	for _, x := range answers {
		var buf bytes.Buffer
		if err := json.Indent(&buf, []byte(x.a.body), "", "  "); err != nil {
			t.Fatalf("%s: %v", x.file, err)
		}
		path := filepath.Join(dir, x.file)
		if *rewrite {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%v (go test ./internal/api -update writes it)", err)
			continue
		}
		if !bytes.Equal(want, buf.Bytes()) {
			t.Errorf("%s is not what the API answers now. If the change is meant: go test ./internal/api -update, "+
				"then make the tests of examples/mcp pass again.\n got: %s\nwant: %s", path, buf.Bytes(), want)
		}
	}
}
