package manager

import (
	"context"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/jobstats"
)

func TestJobStatisticsKeepWaitDurationAndUse(t *testing.T) {
	m, rt, now := newTest(t)
	m.Jobs, _ = jobstats.Open("")
	m.Jobs.Now = m.now
	ctx := context.Background()
	m.Statistics("docs", stats(1))
	m.schedule(ctx)
	name := rt.running["docs"][0]
	queued := now.Add(-3 * time.Minute)
	m.JobStarted("docs", name, Job{Repo: "o/b", Name: "build", RunID: 7, QueuedAt: queued})
	// An idle measurement before the job is not the job's; two during it are.
	for _, u := range []Usage{{CPUPercent: 50, MemoryMB: 400, MemoryLimitMB: 1024, OOMKills: 0}, {CPUPercent: 150, MemoryMB: 900, MemoryLimitMB: 1024, OOMKills: 1}} {
		*now = now.Add(15 * time.Second)
		m.ObserveUsage(map[string]Usage{name: u})
	}
	*now = now.Add(time.Minute)
	m.JobCompleted(ctx, "docs", name, Job{Repo: "o/b", Name: "build"}, "Succeeded")

	rs := m.Jobs.Records()
	if len(rs) != 1 {
		t.Fatalf("records %+v", rs)
	}
	r := rs[0]
	if r.Class != "docs" || r.RunID != 7 || r.Result != "Succeeded" || r.Started.Sub(r.Queued) != 3*time.Minute ||
		r.Ended.Sub(r.Started) != 90*time.Second || r.Samples != 2 || r.CPUMean != 1 || r.CPUMax != 1.5 || r.MemoryMaxMB != 900 || r.OOMKills != 1 {
		t.Fatalf("record %+v", r)
	}
	c := classStatus(t, m, "docs")
	if c.JobStats == nil || c.JobStats.Jobs != 1 || c.JobStats.OOMJobs != 1 || c.JobStats.Suggestion != nil {
		t.Fatalf("status %+v", c.JobStats)
	}
	if other := classStatus(t, m, "check"); other.JobStats != nil {
		t.Fatalf("a class without jobs has statistics: %+v", other.JobStats)
	}
}

func TestJobStatisticsWhenTheContainerGoesFirst(t *testing.T) {
	m, rt, now := newTest(t)
	m.Jobs, _ = jobstats.Open("")
	m.Jobs.Now = m.now
	ctx := context.Background()
	m.Statistics("check", stats(2))
	m.schedule(ctx)
	a, b := rt.running["check"][0], rt.running["check"][1]
	m.JobStarted("check", a, Job{Name: "a"})
	m.JobStarted("check", b, Job{Name: "b"})
	*now = now.Add(2 * time.Minute)
	rt.running["check"] = nil
	gone := *now
	m.reconcile(ctx)
	if n := len(m.Jobs.Records()); n != 0 {
		t.Fatalf("kept before the end was reported: %d", n)
	}
	// The end of a arrives later: it ended when its container went.
	*now = now.Add(time.Minute)
	m.JobCompleted(ctx, "check", a, Job{Name: "a"}, "Failed")
	if rs := m.Jobs.Records(); len(rs) != 1 || rs[0].Job != "a" || rs[0].Result != "Failed" || !rs[0].Ended.Equal(gone) {
		t.Fatalf("records %+v", rs)
	}
	// b's end never comes: it is kept without a result after a while.
	*now = now.Add(goneKeep)
	m.reconcile(ctx)
	if rs := m.Jobs.Records(); len(rs) != 2 || rs[1].Job != "b" || rs[1].Result != "" {
		t.Fatalf("records %+v", rs)
	}
}

func TestJobStatisticsCountTheJobDaemon(t *testing.T) {
	m, rt, _ := newTestHost(t, `{"name":"test","classes":[{"name":"dind","repo":"https://github.com/o/a","labels":["x"],"weight":2,"memoryMB":3072,
	 "runner":{"image":"i","command":["/run.sh"],"docker":{"memoryMB":1024}}}]}`)
	m.Jobs, _ = jobstats.Open("")
	m.Jobs.Now = m.now
	m.DaemonName = func(r string) string { return r + "-docker" }
	ctx := context.Background()
	m.Statistics("dind", stats(1))
	m.schedule(ctx)
	name := rt.running["dind"][0]
	if got := m.MeasureNames(); len(got) != 2 || got[1] != name+"-docker" {
		t.Fatalf("names %v", got)
	}
	m.JobStarted("dind", name, Job{Name: "j"})
	m.ObserveUsage(map[string]Usage{name: {CPUPercent: 100, MemoryMB: 500, MemoryLimitMB: 2048, OOMKills: -1},
		name + "-docker": {CPUPercent: 50, MemoryMB: 700, MemoryLimitMB: 1024, OOMKills: 0}})
	m.JobCompleted(ctx, "dind", name, Job{Name: "j"}, "Succeeded")
	r := m.Jobs.Records()[0]
	if r.CPUMean != 1.5 || r.MemoryMaxMB != 1200 || r.MemoryLimitMB != 3072 || r.OOMKills != 0 {
		t.Fatalf("record %+v", r)
	}
}
