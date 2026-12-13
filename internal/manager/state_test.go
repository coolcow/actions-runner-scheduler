package manager

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/actions/scaleset"
	"github.com/coolcow/actions-runner-scheduler/internal/plan"
)

func TestStateExplainsWhyJobsWaitAndShowsTheirJobs(t *testing.T) {
	m, rt, _ := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(6))
	m.schedule(ctx)
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	m.schedule(ctx) // same reason again: logged once

	sc := &ClassScaler{Manager: m, Class: "check", Acquirer: &noAcquire{}}
	name := rt.running["check"][0]
	started := &scaleset.JobStarted{RunnerName: name}
	started.OwnerName, started.RepositoryName, started.JobDisplayName, started.WorkflowRunID = "o", "a", "build / Check", 42
	_ = sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{JobStartedMessages: []*scaleset.JobStarted{started}})

	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	var st State
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	var e2e, check ClassStatus
	for _, c := range st.Classes {
		switch c.Name {
		case "e2e":
			e2e = c
		case "check":
			check = c
		}
	}
	if e2e.Hold == nil || e2e.Hold.Reason != plan.ReasonBudget || e2e.Hold.Free.CPU != 0 || e2e.Hold.Need.CPU != 4 {
		t.Fatalf("e2e hold %+v", e2e.Hold)
	}
	if check.Hold != nil {
		t.Fatalf("check waits for nothing, hold %+v", check.Hold)
	}
	var job *Job
	for _, r := range check.RunnerList {
		if r.Name == name {
			job = r.Job
		}
	}
	if job == nil || job.Repo != "o/a" || job.RunID != 42 || job.Name != "build / Check" {
		t.Fatalf("job of %s: %+v", name, job)
	}

	kinds := map[string]int{}
	for _, e := range st.Events {
		kinds[e.Kind+"/"+e.Class]++
	}
	if kinds["start/check"] != 1 || kinds["hold/e2e"] != 1 || kinds["job-start/check"] != 1 {
		t.Fatalf("events %v", kinds)
	}
}

func TestBackoffShowsAsHold(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(1))
	m.schedule(ctx)
	rt.running["check"] = nil // exits at once without a job
	*now = now.Add(10e9)
	m.reconcile(ctx)
	m.schedule(ctx)
	for _, c := range m.Status().Classes {
		if c.Name == "check" && (c.Hold == nil || c.Hold.Reason != ReasonBackoff) {
			t.Fatalf("check hold %+v", c.Hold)
		}
	}
	if st := m.State(); st.Events[len(st.Events)-1].Reason != ReasonBackoff {
		t.Fatalf("last event %+v", st.Events[len(st.Events)-1])
	}
}

func TestEventLogIsBounded(t *testing.T) {
	m, _, _ := newTest(t)
	m.mu.Lock()
	for range maxEvents + 10 {
		m.record(Event{Kind: EventStart, Class: "check"})
	}
	n := len(m.events)
	m.mu.Unlock()
	if n != maxEvents {
		t.Fatalf("kept %d events", n)
	}
}
