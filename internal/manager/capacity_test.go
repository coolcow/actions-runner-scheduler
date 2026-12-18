package manager

import (
	"context"
	"github.com/actions/scaleset"
	"testing"
	"time"
)

func TestJobCapacityIsWhatTheHostCanStartNow(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	// Budget 6 cores, all free: 6 check jobs (weight 1), 1 e2e job (weight 4, max 1).
	if c, e := m.JobCapacity("check"), m.JobCapacity("e2e"); c != 6 || e != 1 {
		t.Fatalf("idle host: check %d e2e %d", c, e)
	}
	m.Statistics("check", stats(4))
	m.schedule(ctx)
	// 4 cores busy with check: room for 2 more check jobs. e2e (needs 4) does not fit, but as the
	// most urgent class it takes one job to wait for the budget that frees up.
	if c, e := m.JobCapacity("check"), m.JobCapacity("e2e"); c != 6 || e != 1 {
		t.Fatalf("4 checks running: check %d e2e %d", c, e)
	}
	// Other containers take 2 cores: the host holds its 4 jobs and offers no more.
	m.ObserveExternal(200, 0, time.Minute)
	if c := m.JobCapacity("check"); c != 4 {
		t.Fatalf("external load: check %d", c)
	}
	if m.JobCapacity("unknown") != 0 {
		t.Fatal("unknown class has capacity")
	}
}

func TestABigJobWaitsAndReservesInsteadOfBeingOvertaken(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(6))
	m.schedule(ctx)
	// The host is full of check runners; e2e (priority 4, weight 4) takes one job to wait.
	if e := m.JobCapacity("e2e"); e != 1 {
		t.Fatalf("full host: e2e capacity %d", e)
	}
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	// While it waits it takes no second job, and check gets no new job: the budget that frees up
	// is kept for e2e.
	if e, c := m.JobCapacity("e2e"), m.JobCapacity("check"); e != 1 || c != 6 {
		t.Fatalf("e2e waiting: e2e %d check %d", e, c)
	}
	// Four checks finish: e2e starts in their place, check does not refill the budget.
	for _, name := range append([]string(nil), rt.running["check"][:4]...) {
		_ = rt.Remove(ctx, name)
	}
	m.Statistics("check", stats(6)) // four new check jobs are queued at GitHub
	*now = now.Add(3 * time.Minute)
	m.reconcile(ctx)
	m.schedule(ctx)
	if rt.count("e2e") != 1 || rt.count("check") != 2 {
		t.Fatalf("e2e runners %d, check %d", rt.count("e2e"), rt.count("check"))
	}
}

func TestAClassThatCanNeverFitTakesNoJob(t *testing.T) {
	m, _, _ := newTest(t)
	m.classes["e2e"].cfg.Weight = 7 // budget is 6
	m.Statistics("check", stats(6))
	m.schedule(context.Background())
	if e := m.JobCapacity("e2e"); e != 0 {
		t.Fatalf("e2e capacity %d", e)
	}
}

func TestNoNewJobsWhileBackingOff(t *testing.T) {
	m, _, now := newTest(t)
	m.classes["check"].assigned = 1
	m.classes["check"].retryAt = now.Add(time.Minute)
	if c := m.JobCapacity("check"); c != 1 {
		t.Fatalf("backing off: %d", c)
	}
}

func TestAClassGitHubHoldsBackAgesAndThenTakesAJobToWait(t *testing.T) {
	m, _, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(6))
	m.schedule(ctx)
	// docs (priority 6 like check) has a job queued at GitHub that this full host did not take.
	m.Statistics("docs", &scaleset.RunnerScaleSetStatistic{TotalAvailableJobs: 1})
	if d := m.JobCapacity("docs"); d != 0 {
		t.Fatalf("same priority as the running checks: docs capacity %d", d)
	}
	// After 20 minutes it has aged by one level and outranks check: it takes one job to wait.
	*now = now.Add(20 * time.Minute)
	if d := m.JobCapacity("docs"); d != 1 {
		t.Fatalf("aged: docs capacity %d", d)
	}
	for _, c := range m.Status().Classes {
		if c.Name == "docs" && c.Available != 1 {
			t.Fatalf("status %+v", c)
		}
	}
}

func TestRoomsTellTheCoordinatorWhatStartsAndWhatWaits(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	// 6 units: four checks run, e2e (4 units) does not fit beside them.
	m.Statistics("check", stats(4))
	m.schedule(ctx)
	rooms := map[string]Room{}
	for _, r := range m.Rooms([]string{"e2e", "check", "docs", "unknown"}) {
		rooms[r.Class] = r
	}
	if len(rooms) != 3 {
		t.Fatalf("rooms %v", rooms)
	}
	if r := rooms["check"]; r.Start != 2 || r.Wait != 0 || r.Priority != 6 || r.Stuck != 0 {
		t.Fatalf("check %+v", r)
	}
	if r := rooms["e2e"]; r.Start != 0 || r.Wait != 1 {
		t.Fatalf("e2e %+v, want one job to wait for room (reservation)", r)
	}
	// With the e2e job here it waits, held: the coordinator may move it.
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	for _, r := range m.Rooms([]string{"e2e"}) {
		if r.Stuck != 1 || r.Start+r.Wait != 0 {
			t.Fatalf("e2e %+v", r)
		}
	}
	if n := m.JobCapacity("check"); n < 4 {
		t.Fatalf("check capacity %d", n)
	}
}

func TestCoordinatedClassKeepsNoPlaceForAJobThatMoved(t *testing.T) {
	m, _, _ := newTest(t)
	m.Coordinated = map[string]bool{"e2e": true}
	m.Statistics("check", stats(4))
	m.schedule(context.Background())
	m.Statistics("e2e", stats(1))
	m.Statistics("e2e", stats(0)) // the coordinator gave it to another machine
	for _, c := range m.Status().Classes {
		if c.Name == "e2e" && c.Expected != 0 {
			t.Fatalf("e2e keeps a place: %+v", c)
		}
	}
}

// A coordinated big class on a node full of equally urgent small runners still takes one job to
// wait: the coordinator gives it a job only when no node starts it at once, and once it waits
// here, the room that frees up is kept for it instead of going to the next small job. Without
// that, four cores were never free at once and the big job never started.
func TestACoordinatedBigClassWaitsBesideEquallyUrgentRunners(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.classes["e2e"].cfg.Priority = 6 // as urgent as check
	m.Statistics("check", stats(6))
	m.schedule(ctx)
	if e := m.JobCapacity("e2e"); e != 0 {
		t.Fatalf("not coordinated: e2e capacity %d, want 0 (another node may start it)", e)
	}
	m.Coordinated = map[string]bool{"e2e": true, "check": true}
	room := func(class string) Room {
		t.Helper()
		for _, r := range m.Rooms([]string{class}) {
			return r
		}
		t.Fatalf("no room for %s", class)
		return Room{}
	}
	if r := room("e2e"); r.Start != 0 || r.Wait != 1 {
		t.Fatalf("coordinated e2e %+v, want one job to wait", r)
	}
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	if r := room("e2e"); r.Wait != 0 || r.Stuck != 1 {
		t.Fatalf("e2e waiting %+v, want no second job and the waiting one movable", r)
	}
	// Two checks finish: their room is kept for e2e, check gets no new job.
	for _, name := range append([]string(nil), rt.running["check"][:2]...) {
		_ = rt.Remove(ctx, name)
	}
	m.Statistics("check", stats(4))
	*now = now.Add(time.Minute)
	m.reconcile(ctx)
	m.schedule(ctx)
	if r := room("check"); r.Start != 0 || r.Wait != 0 {
		t.Fatalf("check %+v, want no room while e2e waits", r)
	}
	// Two more finish: e2e starts.
	for _, name := range append([]string(nil), rt.running["check"][:2]...) {
		_ = rt.Remove(ctx, name)
	}
	m.Statistics("check", stats(2))
	*now = now.Add(time.Minute)
	m.reconcile(ctx)
	m.schedule(ctx)
	if rt.count("e2e") != 1 || rt.count("check") != 2 {
		t.Fatalf("e2e runners %d, check %d", rt.count("e2e"), rt.count("check"))
	}
}
