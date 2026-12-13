package manager

import (
	"context"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/override"
	"github.com/coolcow/actions-runner-scheduler/internal/plan"
)

func TestOverrideMakesAProjectExclusiveUntilItEnds(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.SetOverrides(override.File{Overrides: []override.Override{
		{ID: "docs-first", Repos: []string{"o/b"}, Exclusive: true, Until: now.Add(time.Hour), By: "me", Why: "feature"},
	}})
	m.Statistics("check", stats(2))
	m.Statistics("docs", stats(1))
	m.schedule(ctx)
	if len(rt.running["check"]) != 0 || len(rt.running["docs"]) != 1 {
		t.Fatalf("running %v", rt.running)
	}
	st := m.State()
	var check, docs ClassStatus
	for _, c := range st.Classes {
		switch c.Name {
		case "check":
			check = c
		case "docs":
			docs = c
		}
	}
	if check.Hold == nil || check.Hold.Reason != plan.ReasonExclusive || !docs.Exclusive || len(docs.Overrides) != 1 ||
		docs.Repo != "o/b" || len(st.Overrides) != 1 {
		t.Fatalf("check %+v docs %+v", check, docs)
	}
	on := false
	for _, e := range st.Events {
		on = on || (e.Kind == EventOverride && e.Class == "docs" && e.Result == "on" && e.Reason == "docs-first")
	}
	if !on {
		t.Fatalf("no override event: %+v", st.Events)
	}

	*now = now.Add(2 * time.Hour)
	m.schedule(ctx)
	if len(rt.running["check"]) != 2 {
		t.Fatalf("after the end: running %v", rt.running)
	}
	last := m.State().Events
	if e := last[len(last)-1]; e.Kind == EventOverride && e.Result != "off" {
		t.Fatalf("last event %+v", e)
	}
}

func TestOverridePriorityShowsTheConfiguredOne(t *testing.T) {
	m, _, now := newTest(t)
	m.SetOverrides(override.File{Overrides: []override.Override{
		{ID: "x", Classes: []string{"check"}, Priority: new(1), Until: now.Add(time.Hour), By: "me", Why: "w"},
	}})
	for _, c := range m.Status().Classes {
		if c.Name == "check" && (c.Priority != 1 || c.ConfiguredPriority == nil || *c.ConfiguredPriority != 6) {
			t.Fatalf("%+v", c)
		}
	}
	if m.Status().Classes[0].Name != "check" {
		t.Fatal("overridden priority does not sort first")
	}
}
