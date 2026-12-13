package plan

import (
	"reflect"
	"testing"
)

func holdsByName(d Decision) map[string]Hold {
	m := map[string]Hold{}
	for _, h := range d.Holds {
		m[h.Name] = h
	}
	return m
}

func TestExplainGivesTheReasonForEveryWaitingClass(t *testing.T) {
	// e2e does not fit (budget) and reserves the rest; check waits behind it; smoke is at its max.
	smoke := class("smoke", 1, 3)
	smoke.Max = 1
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: smoke, Assigned: 2, Runners: 1},
		{Class: class("e2e", 4, 4), Assigned: 1, WaitingSince: t0},
		{Class: class("check", 1, 6), Assigned: 5, Runners: 4},
	}, t0)
	if len(d.Starts) != 0 {
		t.Fatalf("starts %v, want none", d.Starts)
	}
	h := holdsByName(d)
	if h["smoke"].Reason != ReasonMax || h["smoke"].Waiting != 1 {
		t.Errorf("smoke: %+v", h["smoke"])
	}
	if e := h["e2e"]; e.Reason != ReasonBudget || e.Free != (Budget{CPU: 1, MemoryMB: 1 << 20}) || e.Need.CPU != 4 {
		t.Errorf("e2e: %+v", e)
	}
	if c := h["check"]; c.Reason != ReasonReserved || c.Blocker != "e2e" {
		t.Errorf("check: %+v", c)
	}
}

func TestExplainNamesTheExclusiveClass(t *testing.T) {
	dist := class("dist", 2, 1)
	dist.Exclusive = true
	d := Explain(Budget{CPU: 6, MemoryMB: 1 << 20}, []ClassState{
		{Class: dist, Assigned: 1, Runners: 1},
		{Class: class("check", 1, 6), Assigned: 2},
	}, t0)
	want := []Hold{{Name: "check", Waiting: 2, Effective: 6, Reason: ReasonExclusive, Blocker: "dist",
		Need: Budget{CPU: 1}}}
	if !reflect.DeepEqual(d.Holds, want) {
		t.Fatalf("got %+v, want %+v", d.Holds, want)
	}
}

func TestExplainKeepsPartlyStartedClassesAsHolds(t *testing.T) {
	d := Explain(Budget{CPU: 3, MemoryMB: 1 << 20}, []ClassState{
		{Class: class("check", 1, 6), Assigned: 5},
	}, t0)
	if !reflect.DeepEqual(d.Starts, []Start{{"check", 3}}) {
		t.Fatalf("starts %v", d.Starts)
	}
	if h := holdsByName(d)["check"]; h.Reason != ReasonBudget || h.Waiting != 2 {
		t.Fatalf("hold %+v", h)
	}
}
