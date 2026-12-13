package plan

import (
	"reflect"
	"testing"
)

func warm(name string, weight, priority, n int) Class {
	c := class(name, weight, priority)
	c.Warm = n
	return c
}

// retired is what d retires, without the reasons.
func retired(d Decision) []Start {
	var out []Start
	for _, r := range d.Retire {
		out = append(out, Start{r.Name, r.Count})
	}
	return out
}

func TestWarmRunnersStartWithRoomNobodyNeeds(t *testing.T) {
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: warm("check", 1, 6, 2), Assigned: 1, Runners: 1},
		{Class: warm("e2e", 4, 4, 1)},
	}, t0)
	// e2e is more urgent and takes four units first; check gets the one unit left.
	want := []Start{{"e2e", 1}, {"check", 1}}
	if len(d.Starts) != 0 || !reflect.DeepEqual(d.Warm, want) || len(d.Retire) != 0 {
		t.Fatalf("got %+v, want warm %v", d, want)
	}
}

func TestIdleRunnersCountAsWarm(t *testing.T) {
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: warm("check", 1, 6, 2), Assigned: 1, Runners: 3},
	}, t0)
	if len(d.Warm) != 0 || len(d.Starts) != 0 || len(d.Retire) != 0 {
		t.Fatalf("got %+v: two idle runners are already warm", d)
	}
	// A runner on its way out is no longer warm: one more starts.
	d = Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: warm("check", 1, 6, 2), Assigned: 1, Runners: 3, Leaving: 1},
	}, t0)
	if !reflect.DeepEqual(d.Warm, []Start{{"check", 1}}) {
		t.Fatalf("got %+v", d)
	}
}

func TestWarmRunnersKeepTheMax(t *testing.T) {
	c := warm("smoke", 1, 3, 3)
	c.Max = 2
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{{Class: c, Assigned: 1, Runners: 1}}, t0)
	if !reflect.DeepEqual(d.Warm, []Start{{"smoke", 1}}) {
		t.Fatalf("got %+v", d)
	}
}

func TestNoWarmRunnerWhileAJobWaitsForRoom(t *testing.T) {
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Assigned: 1, WaitingSince: t0},
		{Class: warm("check", 1, 6, 2), Assigned: 3, Runners: 3},
	}, t0)
	if len(d.Warm) != 0 || len(d.Starts) != 0 {
		t.Fatalf("got %+v: e2e reserves the room", d)
	}
}

func TestWaitingJobTakesTheRoomOfIdleRunners(t *testing.T) {
	// Two idle check runners and one idle docs runner hold four of five units; e2e (4) waits.
	// Docs is less urgent and goes first, then one check runner: that frees enough.
	d := Explain(Budget{CPU: 5, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Assigned: 1, WaitingSince: t0},
		{Class: warm("check", 1, 3, 2), Runners: 2},
		{Class: warm("docs", 2, 7, 1), Runners: 1},
	}, t0)
	if len(d.Starts) != 0 || len(d.Warm) != 0 {
		t.Fatalf("got %+v: nothing starts before the idle runners are gone", d)
	}
	want := []Start{{"docs", 1}, {"check", 1}}
	if !reflect.DeepEqual(retired(d), want) {
		t.Fatalf("retire %v, want %v", d.Retire, want)
	}
	if r := d.Retire[0]; r.Reason != RetireRoom || r.For != "e2e" {
		t.Fatalf("retire %+v", r)
	}
	if h := holdsByName(d)["e2e"]; h.Reason != ReasonBudget {
		t.Fatalf("e2e: %+v", h)
	}
	// Once they are gone, e2e starts and the one check runner left stays warm.
	d = Explain(Budget{CPU: 5, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Assigned: 1, WaitingSince: t0},
		{Class: warm("check", 1, 3, 2), Runners: 1},
		{Class: warm("docs", 2, 7, 1)},
	}, t0)
	if !reflect.DeepEqual(d.Starts, []Start{{"e2e", 1}}) || len(d.Warm) != 0 || len(d.Retire) != 0 {
		t.Fatalf("got %+v", d)
	}
}

func TestIdleRunnersStayWhenTheirRoomWouldNotHelp(t *testing.T) {
	// e2e needs 4, busy runners take 4 of 6: even without the idle one it does not fit.
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Assigned: 1, WaitingSince: t0},
		{Class: class("build", 4, 5), Assigned: 1, Runners: 1},
		{Class: warm("check", 1, 6, 1), Runners: 1},
	}, t0)
	if len(d.Retire) != 0 {
		t.Fatalf("retire %v", d.Retire)
	}
}

func TestMemoryOfIdleRunnersIsReclaimedToo(t *testing.T) {
	d := Explain(Budget{CPU: 8, MemoryMB: 8192}, []ClassState{
		{Class: Class{Name: "e2e", Weight: 2, MemoryMB: 4096, Priority: 4}, Assigned: 1, WaitingSince: t0},
		{Class: Class{Name: "check", Weight: 1, MemoryMB: 3072, Priority: 6, Warm: 2}, Runners: 2},
	}, t0)
	if !reflect.DeepEqual(retired(d), []Start{{"check", 1}}) {
		t.Fatalf("got %+v", d)
	}
}

func TestExclusiveClassRetiresIdleRunnersOfOthers(t *testing.T) {
	release := class("release", 2, 1)
	release.Exclusive = true
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: release, Assigned: 1, Runners: 1},
		{Class: warm("check", 1, 6, 2), Assigned: 1, Runners: 3},
	}, t0)
	if !reflect.DeepEqual(retired(d), []Start{{"check", 2}}) || len(d.Warm) != 0 || d.Retire[0].Reason != RetireExclusive {
		t.Fatalf("got %+v", d)
	}
}

func TestWarmRunnerOfAnExclusiveClassDoesNotBlockTheOthers(t *testing.T) {
	release := warm("release", 2, 1, 1)
	release.Exclusive = true
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: release, Runners: 1},
		{Class: class("check", 1, 6), Assigned: 2},
	}, t0)
	if !reflect.DeepEqual(d.Starts, []Start{{"check", 2}}) || len(d.Retire) != 0 {
		t.Fatalf("got %+v: an idle runner of an exclusive class keeps nobody waiting", d)
	}
}

func TestRunnersOnTheirWayOutCountAsFreed(t *testing.T) {
	// One of two idle checks already leaves for e2e; that is enough, the other one stays.
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 2, 4), Assigned: 2, Runners: 1, WaitingSince: t0},
		{Class: warm("check", 2, 6, 2), Runners: 2, Leaving: 1},
	}, t0)
	if len(d.Retire) != 0 {
		t.Fatalf("retire %+v", d.Retire)
	}
}

func TestShrunkBudgetRetiresIdleRunners(t *testing.T) {
	// Load beside the runners left four units; the runners take six, two of them idle.
	d := Explain(Budget{CPU: 4, MemoryMB: 1 << 20}, []ClassState{
		{Class: warm("check", 1, 6, 2), Assigned: 2, Runners: 4},
		{Class: class("e2e", 2, 4), Assigned: 1, Runners: 1},
	}, t0)
	if !reflect.DeepEqual(retired(d), []Start{{"check", 2}}) || len(d.Warm) != 0 || d.Retire[0].Reason != RetireBudget {
		t.Fatalf("got %+v", d)
	}
}

func TestPausedClassWarmsNothing(t *testing.T) {
	c := warm("check", 1, 6, 2)
	c.Paused = true
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{{Class: c}}, t0)
	if len(d.Warm) != 0 {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideStartsNoWarmRunners(t *testing.T) {
	if got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{{Class: warm("check", 1, 6, 2)}}, t0); len(got) != 0 {
		t.Fatalf("got %v: Decide gives the starts for jobs only", got)
	}
}
