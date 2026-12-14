package manager

import (
	"context"
	"slices"
	"testing"
	"time"
)

// warmHostJSON: six units; check keeps two warm runners, e2e (4 units) none.
const warmHostJSON = `{"name":"test","reserveCpus":2,"classes":[
 {"name":"e2e","repo":"https://github.com/o/a","labels":["e2e-heavy"],"weight":4,"priority":4,"max":1,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"check","repo":"https://github.com/o/a","labels":["check"],"weight":1,"priority":6,"warm":2,"runner":{"image":"i","command":["/run.sh"]}}]}`

func TestWarmRunnersWaitForJobsAndAreToppedUp(t *testing.T) {
	m, rt, now := newTestHost(t, warmHostJSON)
	gh := &fakeGitHub{busy: map[string]bool{}}
	m.Release = gh.release
	ctx := context.Background()
	m.schedule(ctx)
	if rt.count("check") != 2 || rt.count("e2e") != 0 {
		t.Fatalf("running %v, want two warm check runners", rt.running)
	}
	// They stay past the grace for idle runners: they are meant to wait.
	*now = now.Add(m.StartGrace + time.Minute)
	m.reconcile(ctx)
	if len(gh.asked) != 0 || rt.count("check") != 2 {
		t.Fatalf("asked %v, running %v", gh.asked, rt.running)
	}
	// A job comes: a warm runner takes it, so no runner starts for the job, only one to keep
	// two warm.
	m.Statistics("check", stats(1))
	m.schedule(ctx)
	if rt.count("check") != 3 {
		t.Fatalf("running %v: the job needs no runner of its own", rt.running)
	}
	m.JobStarted("check", rt.running["check"][0], Job{Name: "lint"})
	m.schedule(ctx)
	if c := classStatus(t, m, "check"); rt.count("check") != 3 || c.Busy != 1 || c.Warm != 2 {
		t.Fatalf("running %v, status %+v", rt.running, c)
	}
}

func TestWaitingJobGetsTheRoomOfWarmRunners(t *testing.T) {
	m, rt, now := newTestHost(t, warmHostJSON)
	gh := &fakeGitHub{busy: map[string]bool{}}
	m.Release = gh.release
	ctx := context.Background()
	m.Statistics("check", stats(2))
	m.schedule(ctx)
	*now = now.Add(time.Second)
	// Two checks work, two warm runners wait: all six units are taken when e2e (4) comes.
	for _, n := range rt.running["check"][:2] {
		m.JobStarted("check", n, Job{})
	}
	m.schedule(ctx)
	if rt.count("check") != 4 {
		t.Fatalf("running %v", rt.running)
	}
	if got := m.JobCapacity("e2e"); got != 1 {
		t.Fatalf("e2e capacity %d: the warm runners' room counts as free", got)
	}
	m.Statistics("e2e", stats(1))
	m.schedule(ctx) // the warm runners go
	m.schedule(ctx) // e2e starts in their room
	if len(gh.released) != 2 || rt.count("e2e") != 1 || rt.count("check") != 2 {
		t.Fatalf("released %v, running %v", gh.released, rt.running)
	}
	if st := m.Status(); st.Used.CPU > st.Budget.CPU {
		t.Fatalf("used %+v of %+v", st.Used, st.Budget)
	}
	ev := m.State().Events
	if !slices.ContainsFunc(ev, func(e Event) bool { return e.Kind == EventRetire && e.Reason == "room" && e.Blocker == "e2e" }) {
		t.Fatalf("no retire event: %+v", ev)
	}
}

func TestWarmRunnerThatTookAJobIsNotRetired(t *testing.T) {
	m, rt, _ := newTestHost(t, warmHostJSON)
	gh := &fakeGitHub{busy: map[string]bool{}}
	m.Release = gh.release
	ctx := context.Background()
	m.Statistics("check", stats(2))
	m.schedule(ctx)
	for _, n := range rt.running["check"][:2] {
		m.JobStarted("check", n, Job{})
	}
	m.schedule(ctx)
	for _, n := range rt.running["check"][2:] {
		gh.busy[n] = true // GitHub gave them jobs; the messages have not come yet
	}
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	m.schedule(ctx)
	if rt.count("check") != 4 || rt.count("e2e") != 0 || len(rt.removed) != 0 {
		t.Fatalf("running %v, removed %v", rt.running, rt.removed)
	}
	if c := classStatus(t, m, "check"); c.Busy != 4 {
		t.Fatalf("%+v", c)
	}
}

func TestNoWarmRunnersOutsideTheSchedule(t *testing.T) {
	host := `{"name":"test","reserveCpus":2,"schedule":{"timeZone":"UTC","windows":[{"from":"20:00","to":"06:00"}]},"classes":[
 {"name":"check","repo":"https://github.com/o/a","labels":["check"],"weight":1,"priority":6,"warm":2,"runner":{"image":"i","command":["/run.sh"]}}]}`
	m, rt, now := newTestHost(t, host)
	gh := &fakeGitHub{busy: map[string]bool{}}
	m.Release = gh.release
	ctx := context.Background()
	*now = time.Date(2026, 11, 8, 23, 0, 0, 0, time.UTC) // inside the window
	m.schedule(ctx)
	if rt.count("check") != 2 {
		t.Fatalf("running %v inside the window", rt.running)
	}
	*now = time.Date(2026, 11, 9, 6, 30, 0, 0, time.UTC) // closed
	m.schedule(ctx)
	m.reconcile(ctx)
	if rt.count("check") != 0 || len(gh.released) != 2 {
		t.Fatalf("running %v, released %v: warm runners leave when the window closes", rt.running, gh.released)
	}
	m.schedule(ctx)
	if rt.count("check") != 0 {
		t.Fatalf("running %v", rt.running)
	}
}

func TestRoomsNameTheWarmRunners(t *testing.T) {
	m, _, _ := newTestHost(t, warmHostJSON)
	m.schedule(context.Background())
	for _, r := range m.Rooms([]string{"check"}) {
		if r.Idle != 2 || r.Start != 6 {
			t.Fatalf("check %+v: two warm runners and four more units", r)
		}
	}
}

func TestIdleRunnersTakeNoJobWhileAnotherClassRunsExclusively(t *testing.T) {
	host := `{"name":"test","reserveCpus":2,"classes":[
 {"name":"release","repo":"https://github.com/o/a","labels":["release"],"weight":2,"priority":1,"exclusive":true,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"check","repo":"https://github.com/o/a","labels":["check"],"weight":1,"priority":6,"warm":1,"runner":{"image":"i","command":["/run.sh"]}}]}`
	m, rt, _ := newTestHost(t, host)
	ctx := context.Background()
	m.schedule(ctx)
	if rt.count("check") != 1 {
		t.Fatalf("running %v", rt.running)
	}
	for _, r := range m.Rooms([]string{"check"}) {
		if r.Idle != 1 {
			t.Fatalf("check %+v", r)
		}
	}
	m.Statistics("release", stats(1))
	m.schedule(ctx)
	for _, r := range m.Rooms([]string{"check"}) {
		if r.Idle != 0 || r.Start != 0 {
			t.Fatalf("check %+v while release runs alone", r)
		}
	}
}

// A coordinated class keeps warm runners only once the coordinator took it: before the node's
// first answer (it just started) or while the coordinator refuses the class, the coordinator
// would refuse the runner's registration, and the failed start would make the class back off.
func TestCoordinatedClassWarmsOnlyOnceTheCoordinatorTookIt(t *testing.T) {
	m, rt, _ := newTestHost(t, warmHostJSON)
	m.Coordinated = map[string]bool{"check": true}
	ctx := context.Background()
	m.schedule(ctx)
	if rt.count("check") != 0 {
		t.Fatalf("running %v before the coordinator took the class", rt.running)
	}
	m.Connected("check")
	m.schedule(ctx)
	if rt.count("check") != 2 {
		t.Fatalf("running %v, want two warm check runners", rt.running)
	}
	m.Disconnected("check", "the machine's configuration in the coordinator has no such class")
	m.schedule(ctx)
	if c := classStatus(t, m, "check"); c.Failures != 0 {
		t.Fatalf("status %+v", c)
	}
}
