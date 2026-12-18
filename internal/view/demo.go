package view

import (
	"cmp"
	"context"
	"math"
	"strconv"
	"sync"
	"time"

	"fmt"
	"github.com/coolcow/arsch/internal/actionscache"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/central"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/diskguard"
	"github.com/coolcow/arsch/internal/imagecache"
	"github.com/coolcow/arsch/internal/jobstats"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/plan"
	"github.com/coolcow/arsch/internal/update"
	"os"
)

// Demo is a Source with made-up but realistic data: two hosts, running runners, a queue with
// reasons. It shows layout and wording before real managers report, and gives a client of the
// REST API something to read.
type Demo struct {
	Now func() time.Time
	// Meta is the build of the overview that shows the demo. The first host runs the same
	// scheduler, the second an older one that needs an update.
	Meta  Meta
	start time.Time
	file  DemoFile
}

// NewDemo creates the demo source.
func NewDemo() *Demo {
	d := &Demo{Now: time.Now, start: time.Now()}
	d.file.now = func() time.Time { return d.Now() }
	return d
}

// Overrides is the override file of the demo, for the REST API to list and change: the demo
// hosts show what it holds.
func (d *Demo) Overrides() *DemoFile { return &d.file }

// DemoFile is the override file of the demo, kept in memory. Until someone changes it, it holds
// one made-up override that moves with the clock; from then on, what was written.
type DemoFile struct {
	now func() time.Time
	mu  sync.Mutex
	// written is the file after the first change, nil before; version counts the changes.
	written []byte
	version int
}

// Get returns the file and its version, like override.Source.
func (f *DemoFile) Get(context.Context) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw := f.written
	if raw == nil {
		nine, now := 9, f.now()
		raw = override.File{Overrides: []override.Override{{ID: "api-later", Classes: []string{"api-ci"}, Priority: &nine,
			Until: now.Truncate(time.Hour).Add(3 * time.Hour), By: "release session", Why: "release candidate goes first today"}}}.Marshal()
	}
	return raw, strconv.Itoa(f.version), nil
}

// Put replaces the file when version is still the one Get returned.
func (f *DemoFile) Put(_ context.Context, content []byte, version, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if version != strconv.Itoa(f.version) {
		return override.ErrConflict
	}
	f.written, f.version = append([]byte{}, content...), f.version+1
	return nil
}

// demoApply shows the overrides in force on a demo host, as its scheduler would.
func demoApply(st *manager.State, active []override.Override) {
	st.Overrides = active
	for i := range st.Classes {
		c := &st.Classes[i]
		pc, ids := override.Apply(plan.Class{Name: c.Name, Priority: c.Priority, Exclusive: c.Exclusive}, c.Repo, st.Host, active)
		if pc.Priority != c.Priority {
			configured := c.Priority
			c.ConfiguredPriority = &configured
		}
		c.Priority, c.Exclusive, c.Paused, c.Overrides = pc.Priority, pc.Exclusive, pc.Paused, ids
		if c.Paused && c.Hold != nil {
			c.Hold.Reason, c.Hold.Blocker = plan.ReasonPaused, ""
		}
	}
}

func ago(now time.Time, d time.Duration) *time.Time { t := now.Add(-d); return &t }

func runner(now time.Time, name string, d time.Duration, job *manager.Job) manager.RunnerStatus {
	r := manager.RunnerStatus{Name: name, Started: now.Add(-d - 20*time.Second)}
	if job != nil {
		r.Busy, r.BusySince, r.Job = true, ago(now, d), job
	}
	return r
}

func job(repo, name string, run int64) *manager.Job {
	return &manager.Job{Repo: repo, Name: name, RunID: run, Event: "pull_request"}
}

// Overview returns the demo data, moving with the clock so the page looks alive.
func (d *Demo) Overview() Overview {
	now := d.Now()
	// Durations grow with the time the demo runs, wrapping every 20 minutes.
	run := now.Sub(d.start) % (20 * time.Minute)
	web, docs, api := "example-org/webapp", "example-org/docs", "example-org/api"
	version := cmp.Or(d.Meta.Version, "dev")
	evening := time.Date(now.Year(), now.Month(), now.Day(), 19, 0, 0, 0, now.Location())
	if !evening.After(now) {
		evening = evening.AddDate(0, 0, 1)
	}
	var overrides []override.Override
	if raw, _, err := d.file.Get(context.Background()); err == nil {
		if f, err := override.Parse(raw); err == nil {
			overrides = f.Active(now)
		}
	}
	overrideOn := manager.Event{Time: now.Add(-25 * time.Minute), Kind: manager.EventOverride, Class: "api-ci", Reason: "api-later", Result: "on"}

	demoDiskFree := int64(143e9)
	build1 := &manager.State{Time: now, Status: manager.Status{
		Host: "build-1", Lifetime: config.LifetimePermanent, Version: version, SchedulerVersion: d.Meta.SchedulerVersion,
		Accepting: true,
		Capacity:  capacity.Capacity{CPUs: 8, MemoryMB: 15900, GPUs: []string{"nvidia"}, CPUModel: "Example 8-core desktop CPU", CPUMHz: 4700},
		Speed:     &capacity.Speed{Score: 182.4, MeasuredAt: now.Add(-3 * time.Hour)},
		Budget:    plan.Budget{CPU: 6, MemoryMB: 9800},
		External:  &plan.Budget{CPU: 1, MemoryMB: 1900},
		Used:      plan.Budget{CPU: 6, MemoryMB: 7680},
		ActionsCache: &actionscache.Stats{MaxBytes: 20e9, UsedBytes: 12_400_000_000, FreeBytes: &demoDiskFree, MinFreeBytes: 5e9,
			Entries: 46, Repositories: 2, Hits: 318, Misses: 41, Saves: 52, Evictions: 7},
		ImageCache: &imagecache.Stats{MaxBytes: 30e9, UsedBytes: 8_700_000_000, FreeBytes: &demoDiskFree, MinFreeBytes: 5e9,
			Items: 214, Hits: 1630, Misses: 122, Saves: 118, Evictions: 3, ServedBytes: 96_300_000_000},
		Disk: &diskguard.Stats{Path: config.DefaultDiskPath, TotalBytes: 500e9, FreeBytes: demoDiskFree, MinFreeBytes: 50e9, TargetFreeBytes: 100e9,
			Cleanups: 2, FreedBytes: 96_400_000_000, Last: &diskguard.Cleanup{Start: now.Add(-31 * time.Hour), End: now.Add(-31*time.Hour + 52*time.Second),
				FreeBefore: 48_700_000_000, FreeAfter: 101_300_000_000, Reached: true, Steps: []diskguard.Step{
					{Name: diskguard.StepLeftovers, FreedBytes: 3_900_000_000}, {Name: diskguard.StepBuildCache, FreedBytes: 26_100_000_000},
					{Name: diskguard.StepImages, FreedBytes: 22_600_000_000, Removed: 9}}}},
		Classes: []manager.ClassStatus{
			{Name: "web-e2e", Repo: web, Weight: 3, Hardening: "standard", Priority: 4, Coordinated: true, ActionsCache: true, Assigned: 1, Runners: 1, Busy: 1, RunnerList: []manager.RunnerStatus{
				runner(now, "web-e2e-build-1-k3x9", 11*time.Minute+run, job(web, "e2e / chromium", 42601337)),
			}},
			{Name: "web-build", Repo: web, Weight: 2, Priority: 4, Warm: 1, Assigned: 0, Hardening: "standard (sudo allowed)", Docker: "rootless"},
			{Name: "web-check", Repo: web, Weight: 1, Hardening: "standard", Priority: 6, Coordinated: true, ActionsCache: true, Assigned: 4, Runners: 1, Busy: 1, Waiting: 3,
				WaitingSince: ago(now, 4*time.Minute+run/2),
				Hold: &plan.Hold{Name: "web-check", Waiting: 3, Effective: 6, Reason: plan.ReasonBudget,
					Free: plan.Budget{CPU: 0, MemoryMB: 2120}, Need: plan.Budget{CPU: 1, MemoryMB: 1024}},
				RunnerList: []manager.RunnerStatus{runner(now, "web-check-build-1-a81f", 3*time.Minute+run, job(web, "test / api", 42601402))}},
			{Name: "docs", Repo: docs, Weight: 2, Hardening: "standard", Priority: 6, Assigned: 2, Runners: 1, Busy: 1, Waiting: 1,
				WaitingSince: ago(now, 9*time.Minute+run/2),
				Hold: &plan.Hold{Name: "docs", Waiting: 1, Effective: 6, Reason: plan.ReasonReserved, Blocker: "web-check",
					Free: plan.Budget{CPU: 0, MemoryMB: 2120}, Need: plan.Budget{CPU: 2, MemoryMB: 3072}},
				RunnerList: []manager.RunnerStatus{runner(now, "docs-build-1-77qd", 14*time.Minute+run, job(docs, "build site", 1188))}},
			{Name: "api-ci", Repo: api, Weight: 2, Priority: 7, Assigned: 0, Hardening: "strict, no LAN"},
		},
	}}
	build1.Events = append(demoPast(now, "build-1", 1, []demoJob{
		{"web-check", web, "lint", 6}, {"web-check", web, "test / api", 9}, {"web-e2e", web, "e2e / chromium", 24},
		{"docs", docs, "build site", 15}, {"web-check", web, "test / unit", 7}, {"web-build", web, "build", 12},
	}), []manager.Event{
		overrideOn,
		{Time: now.Add(-14*time.Minute - run), Kind: manager.EventStart, Class: "docs", Count: 1},
		{Time: now.Add(-14*time.Minute - run), Kind: manager.EventJobStart, Class: "docs", Runner: "docs-build-1-77qd", Job: job(docs, "build site", 1188)},
		{Time: now.Add(-11*time.Minute - run), Kind: manager.EventStart, Class: "web-e2e", Count: 1},
		{Time: now.Add(-11*time.Minute - run), Kind: manager.EventJobStart, Class: "web-e2e", Runner: "web-e2e-build-1-k3x9", Job: job(web, "e2e / chromium", 42601337)},
		{Time: now.Add(-9*time.Minute - run/2), Kind: manager.EventHold, Class: "docs", Count: 1, Reason: plan.ReasonBudget},
		{Time: now.Add(-4*time.Minute - run/2), Kind: manager.EventHold, Class: "web-check", Count: 3, Reason: plan.ReasonBudget},
		{Time: now.Add(-4*time.Minute - run/2), Kind: manager.EventRetire, Class: "web-build", Count: 1, Reason: plan.RetireRoom, Blocker: "web-check"},
		{Time: now.Add(-4*time.Minute - run/2), Kind: manager.EventHold, Class: "docs", Count: 1, Reason: plan.ReasonReserved, Blocker: "web-check"},
		{Time: now.Add(-9*time.Minute - run), Kind: manager.EventJobStart, Class: "web-check", Runner: "web-check-build-1-q2m0", Job: job(web, "lint", 42601390)},
		{Time: now.Add(-19*time.Minute - run), Kind: manager.EventJobStart, Class: "web-check", Runner: "web-check-build-1-p7c1", Job: job(web, "test / e2e", 42601371)},
		{Time: now.Add(-3*time.Minute - run), Kind: manager.EventJobFinish, Class: "web-check", Runner: "web-check-build-1-q2m0", Job: job(web, "lint", 42601390), Result: "succeeded"},
		{Time: now.Add(-3*time.Minute - run), Kind: manager.EventStart, Class: "web-check", Count: 1},
		{Time: now.Add(-7*time.Minute - run), Kind: manager.EventOOM, Class: "web-check", Runner: "web-check-build-1-p7c1", Count: 1, Job: job(web, "test / e2e", 42601371)},
		{Time: now.Add(-6*time.Minute - run), Kind: manager.EventJobFinish, Class: "web-check", Runner: "web-check-build-1-p7c1", Job: job(web, "test / e2e", 42601371), Result: "failed"},
	}...)

	build2 := &manager.State{Time: now, Status: manager.Status{
		Host: "build-2", Lifetime: config.LifetimePermanent, Version: "4c1a2e7", SchedulerVersion: "4c1a2e7",
		Accepting: true,
		Capacity:  capacity.Capacity{CPUs: 4, MemoryMB: 3900, CPUModel: "Example 4-core server CPU", CPUMHz: 2400},
		Speed:     &capacity.Speed{Score: 96.1, MeasuredAt: now.Add(-50 * time.Minute)},
		Budget:    plan.Budget{CPU: 3, MemoryMB: 2560},
		Used:      plan.Budget{CPU: 2, MemoryMB: 1536},
		Disk: &diskguard.Stats{Path: config.DefaultDiskPath, TotalBytes: 120e9, FreeBytes: 9_800_000_000, MinFreeBytes: 12e9, TargetFreeBytes: 24e9,
			Cleanups: 1, FreedBytes: 6_100_000_000, Last: &diskguard.Cleanup{Start: now.Add(-6 * time.Minute), End: now.Add(-5 * time.Minute),
				FreeBefore: 3_700_000_000, FreeAfter: 9_800_000_000, Steps: []diskguard.Step{
					{Name: diskguard.StepLeftovers, FreedBytes: 1_200_000_000}, {Name: diskguard.StepBuildCache, FreedBytes: 2_300_000_000},
					{Name: diskguard.StepImages, FreedBytes: 2_600_000_000, Removed: 4}}}},
		Classes: []manager.ClassStatus{
			{Name: "deploy", Repo: web, Weight: 1, Hardening: "standard", Priority: 1, Assigned: 0,
				Offline: &manager.Offline{Since: now.Add(-7 * time.Minute), Reason: "GitHub rejected the token (expired, revoked or wrong)"}},
			{Name: "web-check", Repo: web, Weight: 1, Hardening: "standard", Priority: 6, Assigned: 1, Runners: 1, Busy: 1, RunnerList: []manager.RunnerStatus{
				runner(now, "web-check-build-2-m4v2", 2*time.Minute+run, job(web, "test / unit", 42601418))}},
			{Name: "web-smoke", Repo: web, Weight: 1, Hardening: "standard", Priority: 3, Assigned: 1, Runners: 1, Busy: 1, RunnerList: []manager.RunnerStatus{
				runner(now, "web-smoke-build-2-1zt8", time.Minute+run, job(web, "smoke", 42601418))}},
			{Name: "api-ci", Repo: api, Weight: 2, Hardening: "standard", Priority: 7,
				Assigned: 1, Waiting: 1, WaitingSince: ago(now, 2*time.Minute),
				Hold: &plan.Hold{Name: "api-ci", Waiting: 1, Effective: 9, Reason: plan.ReasonBudget,
					Free: plan.Budget{CPU: 1, MemoryMB: 1024}, Need: plan.Budget{CPU: 2, MemoryMB: 2048}}},
		},
	}}
	build2.Events = append(demoPast(now, "build-2", 2, []demoJob{
		{"web-check", web, "test / unit", 5}, {"api-ci", api, "integration", 18}, {"web-smoke", web, "smoke", 4}, {"web-check", web, "lint", 6},
	}), []manager.Event{
		overrideOn,
		{Time: now.Add(-2*time.Minute - run), Kind: manager.EventJobStart, Class: "web-check", Runner: "web-check-build-2-m4v2", Job: job(web, "test / unit", 42601418)},
		{Time: now.Add(-2 * time.Minute), Kind: manager.EventHold, Class: "api-ci", Count: 1, Reason: plan.ReasonBudget},
		{Time: now.Add(-90 * time.Second), Kind: manager.EventJobGone, Class: "api-ci", Job: job(api, "integration", 7731), Result: "canceled"},
		{Time: now.Add(-time.Minute - run), Kind: manager.EventJobStart, Class: "web-smoke", Runner: "web-smoke-build-2-1zt8", Job: job(web, "smoke", 42601418)},
	}...)

	workstation := &manager.State{Time: now.Add(-26 * time.Hour), Status: manager.Status{
		Host: "workstation", Lifetime: config.LifetimeTemporary, Version: version, SchedulerVersion: d.Meta.SchedulerVersion,
		Until:    &evening,
		Capacity: capacity.Capacity{CPUs: 16, MemoryMB: 32000, GPUs: []string{"nvidia"}},
		Budget:   plan.Budget{CPU: 4, MemoryMB: 8192},
	}}
	demoUsage(build1, build2)
	demoJobStats(now, build1, build2)
	demoApply(build1, overrides)
	demoApply(build2, overrides)
	return Overview{Time: now, RefreshSeconds: 10, Demo: true, Hosts: []Host{
		{Name: "workstation", Status: HostOff, LastSeen: now.Add(-26 * time.Hour), State: workstation},
		{Name: "build-1", Status: HostOK, LastSeen: now, State: build1},
		{Name: "build-2", Status: HostOK, LastSeen: now, State: build2},
	}, Services: demoServices(now, version)}
}

// demoServices makes up the overview's own services: everything runs the page's build, and a
// newer version waits for the next automatic update.
func demoServices(now time.Time, version string) *Services {
	ok, checked, last := true, now.Add(-12*time.Second), now.Add(-20*time.Hour)
	newer := update.Available{Version: "f00d123", Commit: "f00d1234567890abcdef1234567890abcdef1234", Checks: update.ChecksPassed, Checked: now.Add(-4 * time.Minute)}
	return &Services{
		Overview:    ServiceVersion{Version: version},
		Coordinator: &ServiceVersion{Version: version, Reachable: &ok, Checked: &checked},
		Updater: &UpdaterState{StackReport: update.StackReport{Version: version,
			Services: []update.Service{
				{Name: "coordinator", Image: "ghcr.io/example-org/arsch-view:main", Version: version},
				{Name: "mcp", Image: "ghcr.io/example-org/arsch-mcp:main", Version: version},
				{Name: "updater", Image: "ghcr.io/example-org/arsch-updater:main", Version: version},
				{Name: "view", Image: "ghcr.io/example-org/arsch-view:main", Version: version},
			},
			Available: &newer,
			Update: update.Status{State: update.Current, Target: version, Message: "updated to " + version, Time: &last,
				Compared: &update.Comparison{Version: newer.Version, Newer: true}}},
			LastSeen: now.Add(-8 * time.Second), Status: HostOK, Auto: true, Follow: update.FollowMain, Newer: true},
	}
}

// demoJob is a kind of job a demo host ran before: its class, repository, name and minutes.
type demoJob struct {
	class, repo, name string
	minutes           int
}

// demoPast makes up the jobs a demo host ran during the last day, up to 20 minutes ago, so the
// bands and the decisions have a history: two at a time, one after the other, every tenth one failed. The same
// wall-clock minute gives the same jobs on every call.
func demoPast(now time.Time, host string, seed int, kinds []demoJob) []manager.Event {
	var out []manager.Event
	end := now.Add(-20 * time.Minute).Truncate(time.Minute)
	for slot := range 2 {
		t := end.Add(-24 * time.Hour)
		for i := seed + slot*3; ; i++ {
			k := kinds[i%len(kinds)]
			t = t.Add(time.Duration(2+(i*7+slot)%9) * time.Minute)
			stop := t.Add(time.Duration(k.minutes+(i*5)%7) * time.Minute)
			if stop.After(end) {
				break
			}
			r := fmt.Sprintf("%s-%s-%04x", k.class, host, i*131+slot)
			j := job(k.repo, k.name, int64(42500000+i*17+slot))
			result := "succeeded"
			if i%10 == 3 {
				result = "failed"
			}
			out = append(out,
				manager.Event{Time: t, Kind: manager.EventJobStart, Class: k.class, Runner: r, Job: j},
				manager.Event{Time: stop, Kind: manager.EventJobFinish, Class: k.class, Runner: r, Job: j, Result: result})
			t = stop
		}
	}
	return out
}

// demoUsage gives every demo runner a measurement; the smoke runner works at its memory limit.
func demoUsage(states ...*manager.State) {
	for _, st := range states {
		for i := range st.Classes {
			c := &st.Classes[i]
			for j := range c.RunnerList {
				r := &c.RunnerList[j]
				u := manager.Usage{CPUPercent: 70 * float64(c.Weight), CPUs: float64(c.Weight), MemoryMB: 600 + 300*c.Weight,
					MemoryLimitMB: 1024 * c.Weight, MemoryMaxEvents: 0}
				if c.Name == "web-smoke" {
					u.CPUPercent, u.MemoryMB, u.MemoryMaxEvents, u.Throttled = 95, 1010, 11048, true
				}
				r.Usage = &u
			}
		}
	}
}

// demoProfile is how the jobs of a demo class behave: how many, their mean and peak CPU in
// cores, memory in MB, minutes they run and how many ran out of memory.
type demoProfile struct {
	jobs           int
	cpu, peak      float64
	memMB, minutes float64
	oom            int
}

var demoProfiles = map[string]demoProfile{
	"web-e2e":   {jobs: 180, cpu: 1.4, peak: 3, memMB: 1500, minutes: 22},
	"web-check": {jobs: 640, cpu: 0.6, peak: 0.95, memMB: 860, minutes: 6},
	"docs":      {jobs: 95, cpu: 0.45, peak: 0.9, memMB: 480, minutes: 14},
	"web-build": {jobs: 7, cpu: 1.7, peak: 2, memMB: 1700, minutes: 11},
	"web-smoke": {jobs: 210, cpu: 0.8, peak: 1, memMB: 950, minutes: 4, oom: 3},
	"api-ci":    {jobs: 120, cpu: 1.5, peak: 2, memMB: 1650, minutes: 17},
}

// demoJobStats makes up the kept jobs of the demo classes, the same on every call, and sums them
// up as a node does.
func demoJobStats(now time.Time, states ...*manager.State) {
	for si, st := range states {
		for i := range st.Classes {
			c := &st.Classes[i]
			c.MemoryMB = 2048
			if c.Name == "docs" || c.Name == "web-e2e" {
				c.MemoryMB = 3072
			}
			p, ok := demoProfiles[c.Name]
			if !ok {
				continue
			}
			var recs []jobstats.Record
			x := uint32(2463534242 + si*7919 + i*104729)
			rnd := func() float64 {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				return float64(x%10000) / 10000
			}
			for j := range p.jobs {
				start := now.Add(-time.Duration(j+1) * 30 * 24 * time.Hour / time.Duration(p.jobs+1))
				f := 0.6 + 0.8*rnd()
				r := jobstats.Record{Class: c.Name, Queued: start.Add(-time.Duration(rnd()*rnd()*600) * time.Second), Started: start,
					Ended: start.Add(time.Duration(p.minutes*f*60) * time.Second), Result: "succeeded", Samples: 8,
					CPUMean: p.cpu * f, CPUMax: max(p.cpu*f, min(p.peak, p.peak*(0.7+0.4*rnd()))), MemoryMaxMB: int(p.memMB * (0.5 + 0.6*rnd()))}
				if j%23 == 5 {
					r.Result = "failed"
				}
				if j < p.oom {
					r.OOMKills = 1
				}
				recs = append(recs, r)
			}
			sum := jobstats.Summarize(recs)[c.Name]
			sum.Suggestion = jobstats.Suggest(sum, jobstats.Configured{Weight: c.Weight, MemoryMB: c.MemoryMB})
			c.JobStats = &sum
		}
	}
}

// History makes up a day of load for the active demo hosts: a working day's waves with noise,
// the same for the same minute on every call, so the graphs move only at their right edge.
func (d *Demo) History(window time.Duration) History {
	window = min(max(window, HistoryStep), HistoryKeep)
	now := d.Now()
	h := History{Step: int(historyStep(window) / time.Second), Hosts: map[string][]Sample{}}
	for i, host := range d.Overview().Hosts {
		if host.Status != HostOK {
			continue
		}
		var s series
		st := *host.State
		jobs := demoSpans(&st, now)
		for t := now.Add(-window).Truncate(HistoryStep); !t.After(now); t = t.Add(HistoryStep) {
			x := sampleOf(&st, t)
			x.Busy, x.Done, x.Failed = nil, nil, nil
			for _, j := range jobs {
				add := func(m *map[string]float64) {
					if *m == nil {
						*m = map[string]float64{}
					}
					(*m)[j.class]++
				}
				if j.start.Before(t.Add(HistoryStep)) && j.end.After(t) {
					add(&x.Busy)
				}
				if !j.end.Before(t) && j.end.Before(t.Add(HistoryStep)) && !j.running {
					add(&x.Done)
					if j.failed {
						add(&x.Failed)
					}
				}
			}
			load := demoLoad(t, i)
			x.CPUReserved = math.Min(x.CPUBudget, math.Round(load*x.CPUBudget))
			x.MemoryReservedMB = math.Min(x.MemoryBudgetMB, load*x.MemoryBudgetMB*0.9)
			x.CPU = x.CPUReserved * (0.6 + 0.25*demoNoise(t, i+7))
			x.MemoryMB = x.MemoryReservedMB * (0.65 + 0.2*demoNoise(t, i+13))
			x.Running = x.CPUReserved / 1.5
			x.Waiting = math.Max(0, math.Round((load-0.8)*12))
			s.samples = append(s.samples, x)
		}
		h.Hosts[host.Name] = downsample(s.samples, now.Add(-window), historyStep(window))
	}
	return h
}

// demoSpan is a job of a demo host from its events: start and end (now while it runs).
type demoSpan struct {
	class           string
	start, end      time.Time
	failed, running bool
}

// demoSpans pairs the job-start and job-finish events of a demo host by runner.
func demoSpans(st *manager.State, now time.Time) []demoSpan {
	open := map[string]manager.Event{}
	var out []demoSpan
	for _, e := range st.Events {
		switch e.Kind {
		case manager.EventJobStart:
			open[e.Runner] = e
		case manager.EventJobFinish:
			if s, ok := open[e.Runner]; ok {
				delete(open, e.Runner)
				out = append(out, demoSpan{class: e.Class, start: s.Time, end: e.Time, failed: e.Result == "failed"})
			}
		}
	}
	for _, s := range open {
		out = append(out, demoSpan{class: s.Class, start: s.Time, end: now, running: true})
	}
	return out
}

// demoLoad is a share of the budget between 0 and about 1.1: busy in the working hours, quiet
// at night, with bursts.
func demoLoad(t time.Time, seed int) float64 {
	hour := float64(t.Hour()) + float64(t.Minute())/60
	day := math.Max(0, math.Sin((hour-7)/12*math.Pi))
	burst := 0.5 + 0.5*math.Sin(float64(t.Unix())/1500+float64(seed))
	return math.Max(0, 0.15+0.75*day*burst+0.15*demoNoise(t, seed)-0.05)
}

// demoNoise is a number in [0, 1) that depends only on the minute and the seed.
func demoNoise(t time.Time, seed int) float64 {
	x := uint64(t.Unix()/60)*2654435761 + uint64(seed)*40503
	x ^= x >> 13
	x *= 0x5bd1e995
	x ^= x >> 15
	return float64(x%1000) / 1000
}

// Central is a configuration of the demo machines for the settings of the page, kept in a
// directory of its own under the system's temporary directory: the demo touches nothing real.
func (d *Demo) Central() (*central.Store, error) {
	dir, err := os.MkdirTemp("", "demo-central-")
	if err != nil {
		return nil, err
	}
	s, err := central.Open(dir)
	if err != nil {
		return nil, err
	}
	class := func(name, repo string, weight, priority int, labels string) string {
		return fmt.Sprintf(`{"name": %q, "repo": "https://github.com/example-org/%s", "labels": [%q], "weight": %d, "memoryMB": 2048, "priority": %d,
      "runner": {"image": "ghcr.io/actions/actions-runner", "command": ["/home/runner/run.sh"]}}`, name, repo, labels, weight, priority)
	}
	shared := `{"classes": [` + class("web-check", "webapp", 1, 6, "web-check") + `, ` + class("api-ci", "api", 2, 7, "api-ci") + `]}`
	if err := s.PutClasses([]byte(shared), "demo"); err != nil {
		return nil, err
	}
	docs := map[string]string{
		"build-1": `{"reserveCpus": 2, "reserveMemoryMB": 4096, "catalog": {"classes": ["web-check", "api-ci"]}, "classes": [` +
			class("web-e2e", "webapp", 3, 4, "web-e2e") + `, ` + class("web-build", "webapp", 2, 4, "web-build") + `, ` + class("docs", "docs", 2, 6, "docs") + `]}`,
		"build-2":     `{"reserveCpus": 1, "catalog": {"classes": ["web-check", "api-ci"]}, "classes": [` + class("deploy", "webapp", 1, 1, "deploy") + `, ` + class("web-smoke", "webapp", 1, 3, "web-smoke") + `]}`,
		"workstation": `{"lifetime": "temporary", "offerCpus": 4, "offerMemoryMB": 8192, "catalog": {"classes": ["web-check"]}}`,
	}
	for name, doc := range docs {
		if err := s.PutHost(name, []byte(doc), "demo"); err != nil {
			return nil, fmt.Errorf("demo configuration of %s: %w", name, err)
		}
	}
	return s, nil
}
