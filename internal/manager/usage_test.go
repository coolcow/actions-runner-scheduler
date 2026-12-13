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
