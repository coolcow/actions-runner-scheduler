package manager

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// fakeGitHub answers Release like GitHub: it refuses to take back the registration of a runner
// that has a job.
type fakeGitHub struct {
	mu       sync.Mutex
	busy     map[string]bool
	err      error
	released []string
	asked    []string
}

func (g *fakeGitHub) release(_ context.Context, _, name string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, name)
	if g.err != nil {
		return false, g.err
	}
	if g.busy[name] {
		return true, nil
	}
	g.released = append(g.released, name)
	return false, nil
}

// idleSurplus starts two checks and lets GitHub cancel both jobs before a runner took one.
func idleSurplus(t *testing.T) (*Manager, *fakeRuntime, *fakeGitHub, *time.Time) {
	t.Helper()
	m, rt, now := newTest(t)
	gh := &fakeGitHub{busy: map[string]bool{}}
	m.Release = gh.release
	m.Statistics("check", stats(2))
	m.schedule(context.Background())
	m.Statistics("check", stats(0))
	*now = now.Add(m.StartGrace + time.Second)
	return m, rt, gh, now
}

func TestIdleRunnerIsReleasedAtGitHubBeforeItsContainerGoes(t *testing.T) {
	m, rt, gh, _ := idleSurplus(t)
	m.reconcile(context.Background())
	if len(gh.released) != 2 || len(rt.removed) != 2 || rt.count("check") != 0 {
		t.Fatalf("released %v, removed %v", gh.released, rt.removed)
	}
	if c := classStatus(t, m, "check"); c.Runners != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestIdleRunnerThatTookAJobInTheSameMomentIsNeverStopped(t *testing.T) {
	m, rt, gh, _ := idleSurplus(t)
	working := rt.running["check"][0]
	gh.busy[working] = true // GitHub gave it a job; the message has not arrived yet
	m.reconcile(context.Background())
	if slices.Contains(rt.removed, working) {
		t.Fatalf("the runner with a job was removed: %v", rt.removed)
	}
	c := classStatus(t, m, "check")
	if c.Runners != 1 || c.Busy != 1 {
		t.Fatalf("want the working runner kept and marked busy, got %+v", c)
	}
	// It is not asked again: it counts as busy until its container ends.
	asked := len(gh.asked)
	m.reconcile(context.Background())
	if len(gh.asked) != asked {
		t.Fatalf("asked again: %v", gh.asked)
	}
}

func TestIdleRunnerStaysWhileGitHubCannotBeAsked(t *testing.T) {
	m, rt, gh, _ := idleSurplus(t)
	gh.err = errors.New("GitHub is down")
	m.reconcile(context.Background())
	if len(rt.removed) != 0 || classStatus(t, m, "check").Runners != 2 {
		t.Fatalf("removed %v without knowing whether the runners are idle", rt.removed)
	}
	gh.err = nil
	m.reconcile(context.Background())
	if len(rt.removed) != 2 {
		t.Fatalf("want both removed once GitHub answers, got %v", rt.removed)
	}
}

func TestAdoptedRunnerWithoutAJobGoesOnlyAfterGitHubConfirmedIt(t *testing.T) {
	for _, withGitHub := range []bool{false, true} {
		m, rt, now := newTest(t)
		gh := &fakeGitHub{busy: map[string]bool{"check-test-busy": true}}
		if withGitHub {
			m.Release = gh.release
		}
		rt.running["check"] = []string{"check-test-busy", "check-test-idle"}
		if err := m.Adopt(context.Background()); err != nil {
			t.Fatal(err)
		}
		m.Statistics("check", stats(1)) // GitHub knows one job for the two runners
		*now = now.Add(m.StartGrace + time.Second)
		m.reconcile(context.Background())
		m.reconcile(context.Background())
		want := []string(nil)
		if withGitHub {
			want = []string{"check-test-idle"}
		}
		if !slices.Equal(rt.removed, want) {
			t.Fatalf("with GitHub %v: removed %v, want %v", withGitHub, rt.removed, want)
		}
	}
}

func TestFailedStartBacksOffAndTakesTheRegistrationBack(t *testing.T) {
	m, rt, now := newTest(t)
	gh := &fakeGitHub{busy: map[string]bool{}}
	m.Release = gh.release
	rt.failRun = true
	ctx := context.Background()
	m.Statistics("check", stats(3))
	m.schedule(ctx)
	c := classStatus(t, m, "check")
	if c.Runners != 0 || c.Failures != 1 || c.RetryAt == nil {
		t.Fatalf("want one failure for the round and the budget back, got %+v", c)
	}
	if len(gh.released) != 3 {
		t.Fatalf("want the three registrations taken back, got %v", gh.released)
	}
	ev := m.State().Events
	if last := ev[len(ev)-1]; last.Kind != EventBackoff || last.Reason != BackoffStart || last.Count != 1 {
		t.Fatalf("last event %+v", last)
	}
	// No new attempt, and no new job taken, until the pause is over.
	m.schedule(ctx)
	if len(gh.asked) != 3 {
		t.Fatalf("started again while backing off: %v", gh.asked)
	}
	if h := classStatus(t, m, "check").Hold; h == nil || h.Reason != ReasonBackoff || h.Waiting != 3 {
		t.Fatalf("hold while backing off: %+v", h)
	}
	if got := m.JobCapacity("check"); got != 3 {
		t.Fatalf("capacity %d while backing off, want the 3 jobs it has", got)
	}
	rt.failRun = false
	*now = now.Add(m.RetryBase + time.Second)
	m.schedule(ctx)
	if rt.count("check") != 3 {
		t.Fatalf("want three runners after the pause, got %d", rt.count("check"))
	}
}

func TestRunnerThatCannotBeRegisteredBacksOffToo(t *testing.T) {
	m, _, _ := newTest(t)
	gh := &fakeGitHub{}
	m.Release = gh.release
	m.jit = func(context.Context, string, string) (string, error) { return "", errors.New("token expired") }
	m.Statistics("docs", stats(1))
	m.schedule(context.Background())
	if c := classStatus(t, m, "docs"); c.Failures != 1 || c.Runners != 0 {
		t.Fatalf("%+v", c)
	}
	if len(gh.asked) != 0 {
		t.Fatalf("nothing was registered, nothing to take back: %v", gh.asked)
	}
}

func TestSlowStartDoesNotHoldUpTheOtherClasses(t *testing.T) {
	m, rt, _ := newTest(t)
	ctx := context.Background()
	rt.hold = make(chan struct{})
	m.Statistics("e2e", stats(1))
	m.plan(ctx) // e2e pulls its image …
	if c := classStatus(t, m, "e2e"); c.Runners != 1 {
		t.Fatalf("the starting runner must count against the budget at once: %+v", c)
	}
	m.Statistics("check", stats(5))
	m.plan(ctx) // … and planning goes on meanwhile
	if c := classStatus(t, m, "check"); c.Runners != 2 {
		t.Fatalf("want the two units beside e2e planned for check, got %+v", c)
	}
	// A runner that is still starting is not taken for a dead or an idle one.
	m.Statistics("e2e", stats(0))
	m.reconcile(ctx)
	if c := classStatus(t, m, "e2e"); c.Runners != 1 {
		t.Fatalf("starting runner dropped: %+v", c)
	}
	close(rt.hold)
	m.starting.Wait()
	if rt.count("e2e") != 1 || rt.count("check") != 2 {
		t.Fatalf("running: %v", rt.running)
	}
}

func TestStartsUnderWayFinishWhenTheManagerStops(t *testing.T) {
	m, rt, _ := newTest(t)
	rt.hold = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	m.Statistics("check", stats(1))
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, time.Hour) }()
	for classStatus(t, m, "check").Runners == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	close(rt.hold) // the start goes through although the manager's context ended
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	if rt.count("check") != 1 {
		t.Fatalf("the start under way was cut off: %v", rt.running)
	}
}

const scheduledHostJSON = `{"name":"night","reserveCpus":2,
 "schedule":{"timeZone":"UTC","windows":[{"from":"20:00","to":"06:00"}]},
 "classes":[{"name":"check","repo":"https://github.com/o/a","labels":["check"],"weight":1,"priority":6,"runner":{"image":"i","command":["/run.sh"]}}]}`

func TestOutsideTheScheduleTheHostTakesNoNewJobsButFinishesItsOwn(t *testing.T) {
	m, rt, now := newTestHost(t, scheduledHostJSON)
	ctx := context.Background()
	*now = time.Date(2026, 11, 8, 23, 0, 0, 0, time.UTC)
	if got := m.JobCapacity("check"); got != 6 {
		t.Fatalf("capacity inside the window = %d, want 6", got)
	}
	m.Statistics("check", stats(2))
	m.schedule(ctx)
	first := rt.running["check"][0]
	m.JobStarted("check", first, Job{})

	*now = time.Date(2026, 11, 9, 6, 30, 0, 0, time.UTC) // the window closed
	if st := m.Status(); st.Accepting {
		t.Fatal("status says the host accepts jobs outside its window")
	}
	if got := m.JobCapacity("check"); got != 2 {
		t.Fatalf("capacity outside the window = %d, want only the 2 jobs it has", got)
	}
	// The session stays open, so the end of a job arrives and no runner starts for a job that
	// is long done.
	sc := &ClassScaler{Manager: m, Class: "check", Acquirer: &noAcquire{}}
	_ = sc.Scale(ctx, completed(first, 1))
	m.schedule(ctx)
	if got := m.JobCapacity("check"); got != 1 {
		t.Fatalf("capacity = %d, want 1", got)
	}
	if c := classStatus(t, m, "check"); c.Runners != 1 || c.Waiting != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestStatusShowsWhetherAClassReachesGitHub(t *testing.T) {
	m, _, now := newTest(t)
	if o := classStatus(t, m, "docs").Offline; o == nil || o.Reason != "" {
		t.Fatalf("before the first session: %+v", o)
	}
	m.Connected("docs")
	if o := classStatus(t, m, "docs").Offline; o != nil {
		t.Fatalf("connected: %+v", o)
	}
	lost := *now
	m.Disconnected("docs", "unauthorized")
	*now = now.Add(time.Minute)
	m.Disconnected("docs", "unauthorized")
	if o := classStatus(t, m, "docs").Offline; o == nil || o.Reason != "unauthorized" || !o.Since.Equal(lost) {
		t.Fatalf("lost: %+v", o)
	}
}

func TestHealthEndpoint(t *testing.T) {
	m, _, _ := newTest(t)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("healthz before Run: %d", rec.Code)
	}
	m.beat.Store(time.Now().Add(-3 * time.Minute).UnixNano())
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 503 {
		t.Fatalf("healthz with a stuck loop: %d", rec.Code)
	}
}
