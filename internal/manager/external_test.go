package manager

import (
	"context"
	"testing"
	"time"
)

func TestExternalLoadShrinksTheBudgetAndKeepsThePeak(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	full := m.Status().Budget
	// Two cores and 10 GB used by containers outside the runners.
	m.ObserveExternal(180, 10000, 5*time.Minute)
	if b, e := m.Status().Budget, m.Status().External; b.CPU != full.CPU-2 || b.MemoryMB != full.MemoryMB-10000 || e == nil || e.CPU != 2 {
		t.Fatalf("budget %+v external %+v (full %+v)", b, e, full)
	}
	m.Statistics("check", stats(10))
	m.schedule(ctx)
	if got := rt.count("check"); got != full.CPU-2 {
		t.Fatalf("started %d, want %d", got, full.CPU-2)
	}
	// The load drops, but its peak keeps its room within the window ...
	*now = now.Add(time.Minute)
	m.ObserveExternal(2, 500, 5*time.Minute)
	if b := m.Status().Budget; b.CPU != full.CPU-2 {
		t.Fatalf("peak forgotten too early: %+v", b)
	}
	// ... and is given back after it; a few idle containers cost no core.
	*now = now.Add(5 * time.Minute)
	m.ObserveExternal(3, 500, 5*time.Minute)
	if b := m.Status().Budget; b.CPU != full.CPU || b.MemoryMB != full.MemoryMB-500 {
		t.Fatalf("after the window: %+v", b)
	}
	// Running runners are never stopped when the budget shrinks.
	m.ObserveExternal(800, 0, 5*time.Minute)
	m.schedule(ctx)
	if got := rt.count("check"); got < full.CPU-2 {
		t.Fatalf("runners stopped: %d", got)
	}
	if n := m.MaxRunners(m.Offered()[0]); n == 0 {
		t.Fatal("max runners follows the external load")
	}
}
