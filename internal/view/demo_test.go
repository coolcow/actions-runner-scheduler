package view

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/override"
)

// The demo is what a newcomer sees first, on the page and through the API: its hosts must look
// like real reports, and its overrides must behave like the file at GitHub.
func TestDemoHostsLookLikeReports(t *testing.T) {
	d := NewDemo()
	now := time.Date(2026, 11, 9, 12, 20, 0, 0, time.UTC)
	d.Now = func() time.Time { return now }
	d.Meta = Meta{Version: "v1.2.0", SchedulerVersion: "abc1234"}

	o := d.Overview()
	if len(o.Hosts) != 3 {
		t.Fatalf("%d hosts", len(o.Hosts))
	}
	for _, h := range o.Hosts {
		st := h.State
		if st.Version == "" || st.Lifetime == "" || (st.Until == nil && !st.Accepting) {
			t.Errorf("%s: version %q, lifetime %q, accepting %v without a schedule", h.Name, st.Version, st.Lifetime, st.Accepting)
		}
		for _, c := range st.Classes {
			if c.Repo == "" {
				t.Errorf("%s: class %s has no repository", h.Name, c.Name)
			}
			if c.Name == "api-ci" && (c.Priority != 9 || c.ConfiguredPriority == nil || *c.ConfiguredPriority != 7 || len(c.Overrides) != 1) {
				t.Errorf("%s: the override does not show on class api-ci: %+v", h.Name, c)
			}
		}
	}
	// The first host runs the scheduler of the overview that shows it, the second an older one.
	if o.Hosts[1].State.SchedulerVersion != "abc1234" || o.Hosts[2].State.SchedulerVersion == "abc1234" {
		t.Fatalf("scheduler versions: %q and %q", o.Hosts[1].State.SchedulerVersion, o.Hosts[2].State.SchedulerVersion)
	}
}

func TestDemoOverridesBehaveLikeTheFile(t *testing.T) {
	d := NewDemo()
	now := time.Date(2026, 11, 9, 12, 20, 0, 0, time.UTC)
	d.Now = func() time.Time { return now }
	ctx, file := context.Background(), d.Overrides()
	active := func() []override.Override {
		raw, _, err := file.Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f, err := override.Parse(raw)
		if err != nil || len(f.Invalid) != 0 {
			t.Fatalf("the demo file is not an override file: %v %v", err, f.Invalid)
		}
		return f.Active(now)
	}

	// Untouched, its one override moves with the clock and never runs out.
	if a := active(); len(a) != 1 || !a[0].Until.Equal(time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("at the start: %+v", a)
	}
	now = now.Add(5 * time.Hour)
	if a := active(); len(a) != 1 || a[0].Validate(now) != nil {
		t.Fatalf("five hours later: %+v", a)
	}

	// A write needs the version that was read, like a file at GitHub.
	_, version, _ := file.Get(ctx)
	if err := file.Put(ctx, override.File{}.Marshal(), version, "clear"); err != nil {
		t.Fatal(err)
	}
	if err := file.Put(ctx, []byte(`{"overrides":[]}`), version, "late"); !errors.Is(err, override.ErrConflict) {
		t.Fatalf("a write over an old version: %v", err)
	}
	// What was written stays, also when it is nothing: the made-up override does not return.
	if a := active(); len(a) != 0 || len(d.Overview().Hosts[1].State.Overrides) != 0 {
		t.Fatalf("after clearing: %+v", a)
	}
}
