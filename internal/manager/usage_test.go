package manager

import (
	"context"
	"testing"
)

func TestUsageShowsOnTheRunnerAndMarksThrottling(t *testing.T) {
	m, rt, _ := newTest(t)
	m.Statistics("docs", stats(1))
	m.schedule(context.Background())
	name := rt.running["docs"][0]
	if got := m.RunnerNames(); len(got) != 1 || got[0] != name {
		t.Fatalf("names %v", got)
	}
	usage := func() *Usage {
		for _, c := range m.Status().Classes {
			for _, r := range c.RunnerList {
				if r.Name == name {
					return r.Usage
				}
			}
		}
		return nil
	}
	if usage() != nil {
		t.Fatal("usage before the first measurement")
	}
	m.ObserveUsage(map[string]Usage{name: {CPUPercent: 150, MemoryMB: 1000, MemoryLimitMB: 1024, MemoryMaxEvents: 5}, "other": {}})
	u := usage()
	if u == nil || u.CPUs != 2 || u.CPUPercent != 150 || u.Throttled {
		t.Fatalf("first measurement %+v (the quota is the weight; no throttling without a previous count)", u)
	}
	m.ObserveUsage(map[string]Usage{name: {MemoryMB: 1020, MemoryLimitMB: 1024, MemoryMaxEvents: 90}})
	if u := usage(); !u.Throttled {
		t.Fatalf("counter rose, want throttled: %+v", u)
	}
	m.ObserveUsage(map[string]Usage{name: {MemoryMB: 300, MemoryLimitMB: 1024, MemoryMaxEvents: 90}})
	if u := usage(); u.Throttled {
		t.Fatalf("counter still, want not throttled: %+v", u)
	}
}

func TestOutOfMemoryKillIsLoggedWithTheJob(t *testing.T) {
	m, rt, _ := newTest(t)
	m.Statistics("docs", stats(1))
	m.schedule(context.Background())
	name := rt.running["docs"][0]
	m.JobStarted("docs", name, Job{Repo: "example-org/docs", Name: "build"})
	ooms := func() []Event {
		var out []Event
		for _, e := range m.State().Events {
			if e.Kind == EventOOM {
				out = append(out, e)
			}
		}
		return out
	}
	m.ObserveUsage(map[string]Usage{name: {MemoryMB: 1000, MemoryLimitMB: 1024, OOMKills: 0}})
	if len(ooms()) != 0 {
		t.Fatalf("oom event without a kill: %+v", ooms())
	}
	m.ObserveUsage(map[string]Usage{name: {MemoryMB: 1000, MemoryLimitMB: 1024, OOMKills: 2}})
	m.ObserveUsage(map[string]Usage{name: {MemoryMB: 1000, MemoryLimitMB: 1024, OOMKills: 2}})
	got := ooms()
	if len(got) != 1 || got[0].Class != "docs" || got[0].Runner != name || got[0].Count != 2 || got[0].Job == nil || got[0].Job.Name != "build" {
		t.Fatalf("oom events %+v, want one with two kills and the job", got)
	}
	m.ObserveUsage(map[string]Usage{name: {OOMKills: -1}})
	m.ObserveUsage(map[string]Usage{name: {OOMKills: 3}})
	if got := ooms(); len(got) != 2 || got[1].Count != 1 {
		t.Fatalf("after an unreadable count: %+v, want one more kill", got)
	}
}

func TestOutOfMemoryKillSeenAtTheFirstMeasurement(t *testing.T) {
	m, rt, _ := newTest(t)
	m.Statistics("docs", stats(1))
	m.schedule(context.Background())
	name := rt.running["docs"][0]
	m.ObserveUsage(map[string]Usage{name: {OOMKills: 1}})
	n := 0
	for _, e := range m.State().Events {
		if e.Kind == EventOOM {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d oom events, want 1: the counter starts at 0 with the container", n)
	}
}
