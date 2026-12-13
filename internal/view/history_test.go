package view

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/manager"
	"github.com/coolcow/actions-runner-scheduler/internal/plan"
)

func loaded(host string, cpu float64, busy, waiting int) manager.State {
	st := state(host, config.LifetimeTemporary, busy)
	st.Budget, st.Used = plan.Budget{CPU: 4, MemoryMB: 8192}, plan.Budget{CPU: busy, MemoryMB: 1024 * busy}
	st.Classes[0].Waiting = waiting
	st.Classes[0].RunnerList = []manager.RunnerStatus{{Name: "r", Busy: true,
		Usage: &manager.Usage{CPUPercent: cpu * 100, MemoryMB: 500}}}
	return st
}

func TestHistoryAveragesReportsPerMinute(t *testing.T) {
	r, c := newRegistry(t)
	report(t, r, "secret", loaded("dev", 1, 1, 0))
	c.t = c.t.Add(20 * time.Second)
	report(t, r, "secret", loaded("dev", 2, 3, 2))
	c.t = c.t.Add(time.Minute)
	report(t, r, "secret", loaded("dev", 4, 2, 0))

	h := r.History(time.Hour)
	got := h.Hosts["dev"]
	if h.Step != 60 || len(got) != 2 {
		t.Fatalf("step %d, %d samples: %+v", h.Step, len(got), got)
	}
	if s := got[0]; s.CPU != 1.5 || s.CPUReserved != 2 || s.Running != 2 || s.Waiting != 1 || s.CPUBudget != 4 ||
		s.MemoryMB != 500 || s.MemoryReservedMB != 2048 || s.Time != c.t.Add(-80*time.Second).Unix() {
		t.Fatalf("first minute %+v", s)
	}
	if s := got[1]; s.CPU != 4 || s.Running != 2 {
		t.Fatalf("second minute %+v", s)
	}
}

func TestHistoryKeepsADayAndLongWindowsAreCoarser(t *testing.T) {
	r, c := newRegistry(t)
	for i := range 30 * 60 { // 30 hours, one report a minute
		report(t, r, "secret", loaded("dev", float64(i%2), 0, 0))
		c.t = c.t.Add(time.Minute)
	}
	if n := len(r.hosts["dev"].load.samples); n != 24*60+1 {
		t.Fatalf("kept %d samples, want a day", n)
	}
	h := r.History(48 * time.Hour)
	if h.Step != 240 || len(h.Hosts["dev"]) > historyPoints+1 {
		t.Fatalf("a day: step %d, %d points", h.Step, len(h.Hosts["dev"]))
	}
	for _, s := range h.Hosts["dev"] {
		if s.Time%240 != 0 || s.CPU != 0.5 {
			t.Fatalf("point %+v: aligned to the step and averaged", s)
		}
	}
	if h := r.History(time.Hour); h.Step != 60 || len(h.Hosts["dev"]) != 60 {
		t.Fatalf("an hour: step %d, %d points", h.Step, len(h.Hosts["dev"]))
	}
}

func TestHistoryEndpoint(t *testing.T) {
	r, _ := newRegistry(t)
	report(t, r, "secret", loaded("dev", 1, 1, 0))
	for path, step := range map[string]int{"/api/history": 60, "/api/history?hours=24": 240, "/api/history?hours=99": 240, "/api/history?hours=x": 60} {
		rec := httptest.NewRecorder()
		Handler(r, r, nil, Meta{}).ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		var h History
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil || h.Step != step || len(h.Hosts["dev"]) != 1 {
			t.Fatalf("%s: %v %+v", path, err, h)
		}
	}
	d := NewDemo()
	rec := httptest.NewRecorder()
	Handler(d, nil, nil, Meta{}).ServeHTTP(rec, httptest.NewRequest("GET", "/api/history?hours=6", nil))
	var h History
	if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil || len(h.Hosts) != 2 || len(h.Hosts["build-1"]) < 300 {
		t.Fatalf("demo history: %v, %d hosts", err, len(h.Hosts))
	}
	for _, s := range h.Hosts["build-1"] {
		if s.CPUReserved > s.CPUBudget || s.CPU > s.CPUReserved || s.MemoryReservedMB > s.MemoryBudgetMB {
			t.Fatalf("demo sample out of bounds %+v", s)
		}
	}
}

func TestHistoryKeepsTheJobsOfEachClass(t *testing.T) {
	r, c := newRegistry(t)
	cls := func(st manager.State) string { return st.Classes[0].Name }
	finish := func(at time.Time, class, result string) manager.Event {
		return manager.Event{Time: at, Kind: "job-finish", Class: class, Result: result}
	}
	// The first report after the overview started: its events are older and count nothing.
	st := loaded("dev", 1, 2, 0)
	old := finish(c.t.Add(-time.Hour), cls(st), "succeeded")
	st.Events = []manager.Event{old}
	report(t, r, "secret", st)
	c.t = c.t.Add(20 * time.Second)
	st = loaded("dev", 1, 0, 0)
	st.Events = append(st.Events, old,
		finish(c.t.Add(-time.Second), cls(st), "succeeded"), finish(c.t, cls(st), "Failed"))
	report(t, r, "secret", st)
	// The next report repeats those events: they count once.
	c.t = c.t.Add(10 * time.Second)
	report(t, r, "secret", st)

	got := r.History(time.Hour).Hosts["dev"]
	if len(got) != 1 {
		t.Fatalf("samples %+v", got)
	}
	s, name := got[0], cls(st)
	if s.Done[name] != 2 || s.Failed[name] != 1 || s.Busy[name] != 0.67 {
		t.Fatalf("done %v, failed %v, busy %v; want 2, 1 and 0.67 (2, 0, 0 averaged)", s.Done, s.Failed, s.Busy)
	}
}
