package plan

import (
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

func class(name string, weight, priority int) Class {
	return Class{Name: name, Weight: weight, Priority: priority}
}

func TestStartsWithinBudgetByPriority(t *testing.T) {
	got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("check", 1, 6), Assigned: 5},
		{Class: class("smoke", 3, 3), Assigned: 1},
	}, t0)
	want := []Start{{"smoke", 1}, {"check", 3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRunningRunnersCountAgainstTheBudget(t *testing.T) {
	got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Assigned: 1, Runners: 1},
		{Class: class("check", 1, 6), Assigned: 4, Runners: 1},
	}, t0)
	want := []Start{{"check", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestReservationKeepsSmallJobsFromOvertakingABigOne(t *testing.T) {
	// Four checks run, E2E (weight 4) waits: no further check may start, or E2E never fits.
	got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Assigned: 1, WaitingSince: t0},
		{Class: class("check", 1, 6), Assigned: 8, Runners: 4},
	}, t0)
	if len(got) != 0 {
		t.Fatalf("got %v, want nothing", got)
	}
}

func TestMaxLimitsAClassWithoutBlockingOthers(t *testing.T) {
	got := Decide(Budget{CPU: 8, MemoryMB: 1 << 20}, []ClassState{
		{Class: Class{Name: "smoke", Weight: 3, Priority: 3, Max: 1}, Assigned: 3, Runners: 1},
		{Class: class("check", 1, 6), Assigned: 2},
	}, t0)
	want := []Start{{"check", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestExclusiveClassBlocksAllOthers(t *testing.T) {
	got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: Class{Name: "release", Weight: 6, Priority: 2, Exclusive: true}, Assigned: 1, Runners: 1},
		{Class: class("check", 1, 6), Assigned: 3},
	}, t0)
	if len(got) != 0 {
		t.Fatalf("got %v, want nothing", got)
	}
}

func TestAgingLetsALongWaitingClassMoveUp(t *testing.T) {
	states := []ClassState{
		{Class: class("web-check", 2, 6), Assigned: 1, WaitingSince: t0.Add(-1 * time.Minute)},
		{Class: Class{Name: "docs", Weight: 2, Priority: 7, AgingStep: 10 * time.Minute}, Assigned: 1, WaitingSince: t0.Add(-25 * time.Minute)},
	}
	got := Decide(Budget{CPU: 2, MemoryMB: 1 << 20}, states, t0)
	want := []Start{{"docs", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestEqualPriorityGoesToTheLongerWait(t *testing.T) {
	got := Decide(Budget{CPU: 2, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("web-check", 2, 6), Assigned: 1, WaitingSince: t0.Add(-1 * time.Minute)},
		{Class: class("docs", 2, 6), Assigned: 1, WaitingSince: t0.Add(-5 * time.Minute)},
	}, t0)
	want := []Start{{"docs", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNothingWaitingStartsNothing(t *testing.T) {
	if got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{{Class: class("check", 1, 6), Assigned: 2, Runners: 2}}, t0); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestMemoryLimitsLikeCPU(t *testing.T) {
	got := Decide(Budget{CPU: 8, MemoryMB: 7000}, []ClassState{
		{Class: Class{Name: "docs", Weight: 2, Priority: 6, MemoryMB: 3072}, Assigned: 3},
	}, t0)
	want := []Start{{"docs", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPausedClassStartsNothingAndReservesNothing(t *testing.T) {
	now := time.Date(2026, 11, 9, 16, 0, 0, 0, time.UTC)
	states := []ClassState{
		{Class: Class{Name: "smoke", Weight: 2, MemoryMB: 1, Priority: 3, Paused: true, Exclusive: true}, Assigned: 2},
		{Class: Class{Name: "check", Weight: 2, MemoryMB: 1, Priority: 6}, Assigned: 1},
	}
	d := Explain(Budget{CPU: 2, MemoryMB: 10}, states, now)
	if len(d.Starts) != 1 || d.Starts[0].Name != "check" {
		t.Fatalf("starts %+v: the paused class neither starts nor holds the budget or exclusivity", d.Starts)
	}
	if len(d.Holds) != 1 || d.Holds[0].Name != "smoke" || d.Holds[0].Reason != ReasonPaused {
		t.Fatalf("holds %+v", d.Holds)
	}
}

// GitHub takes a job back that waited about five minutes for room and assigns it anew half a
// second later. In between the class has no waiting job, and its place must not go to a less
// urgent class.
func TestExpectedJobKeepsTheReservation(t *testing.T) {
	states := []ClassState{
		{Class: class("e2e", 4, 4), Expected: 1, WaitingSince: t0.Add(-5 * time.Minute)},
		{Class: class("check", 1, 6), Assigned: 8, Runners: 4},
	}
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, states, t0)
	if len(d.Starts) != 0 {
		t.Fatalf("starts %v: check took the room e2e waits for", d.Starts)
	}
	want := []Hold{{Name: "check", Waiting: 4, Effective: 6, Reason: ReasonReserved, Blocker: "e2e",
		Free: Budget{CPU: 2, MemoryMB: 1 << 20}, Need: Budget{CPU: 1}}}
	if !reflect.DeepEqual(d.Holds, want) {
		t.Fatalf("holds %+v, want %+v", d.Holds, want)
	}
	// Without the expected job the two free units go to check: the reservation is over.
	states[0].Expected = 0
	if got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, states, t0); !reflect.DeepEqual(got, []Start{{"check", 2}}) {
		t.Fatalf("got %v", got)
	}
}

func TestExpectedJobKeepsTheRoomItFitsInto(t *testing.T) {
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("e2e", 4, 4), Expected: 1},
		{Class: class("check", 1, 6), Assigned: 6},
	}, t0)
	// e2e starts nothing (the job is not here), but four units stay free for it.
	if !reflect.DeepEqual(d.Starts, []Start{{"check", 2}}) {
		t.Fatalf("starts %v", d.Starts)
	}
	h := holdsByName(d)
	if c := h["check"]; c.Reason != ReasonReserved || c.Blocker != "e2e" || c.Waiting != 4 || c.Free.CPU != 0 {
		t.Fatalf("check: %+v", c)
	}
	if _, ok := h["e2e"]; ok {
		t.Fatalf("e2e has no waiting job and needs no reason: %+v", h["e2e"])
	}
}

func TestClassBehindKeptRoomReservesWhenItWouldNotFitAnyway(t *testing.T) {
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("smoke", 2, 3), Expected: 1},
		{Class: class("e2e", 4, 4), Assigned: 1},
		{Class: class("check", 1, 6), Assigned: 1, Runners: 1},
		{Class: class("docs", 2, 7), Assigned: 2, Runners: 1},
	}, t0)
	// 3 of 6 used, 2 kept for smoke: e2e (4) fits neither with nor without the kept room.
	h := holdsByName(d)
	if e := h["e2e"]; e.Reason != ReasonBudget || e.Free.CPU != 1 {
		t.Fatalf("e2e: %+v", e)
	}
	if c := h["docs"]; c.Reason != ReasonReserved || c.Blocker != "e2e" {
		t.Fatalf("docs: %+v", c)
	}
	if len(d.Starts) != 0 {
		t.Fatalf("starts %v", d.Starts)
	}
}

func TestExpectedJobAloneStartsNothing(t *testing.T) {
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{{Class: class("e2e", 4, 4), Expected: 2}}, t0)
	if len(d.Starts) != 0 || len(d.Holds) != 0 {
		t.Fatalf("got %+v", d)
	}
}

func TestExpectedJobOfAnExclusiveClassKeepsTheOthersWaiting(t *testing.T) {
	release := class("release", 2, 1)
	release.Exclusive = true
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: release, Expected: 1},
		{Class: class("check", 1, 6), Assigned: 2},
	}, t0)
	if len(d.Starts) != 0 {
		t.Fatalf("starts %v", d.Starts)
	}
	if h := holdsByName(d)["check"]; h.Reason != ReasonExclusive || h.Blocker != "release" {
		t.Fatalf("check: %+v", h)
	}
}

func TestExpectedJobKeepsNoPlaceForAPausedClassOrBeyondTheMax(t *testing.T) {
	paused := class("e2e", 4, 4)
	paused.Paused = true
	atMax := Class{Name: "smoke", Weight: 3, Priority: 3, Max: 1}
	got := Decide(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: paused, Expected: 1},
		{Class: atMax, Assigned: 1, Runners: 1, Expected: 1},
		{Class: class("check", 1, 6), Assigned: 5},
	}, t0)
	if !reflect.DeepEqual(got, []Start{{"check", 3}}) {
		t.Fatalf("got %v, want the three free units for check", got)
	}
}

func TestExpectedJobWaitsItsTurnBehindAMoreUrgentClass(t *testing.T) {
	got := Decide(Budget{CPU: 4, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("check", 1, 6), Assigned: 2},
		{Class: class("e2e", 4, 4), Expected: 1},
		{Class: class("smoke", 3, 3), Assigned: 1},
	}, t0)
	// smoke starts first; e2e no longer fits and reserves the rest, so check waits.
	if !reflect.DeepEqual(got, []Start{{"smoke", 1}}) {
		t.Fatalf("got %v", got)
	}
}
