package manager

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/config"
)

type fakeRuntime struct {
	mu      sync.Mutex
	running map[string][]string // class -> names
	removed []string
	failRun bool
	// hold, when set, makes every Start wait until it is closed (a slow image pull).
	hold chan struct{}
}

func (f *fakeRuntime) Start(ctx context.Context, c config.Class, name, jit string) error {
	if f.hold != nil {
		select {
		case <-f.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRun {
		return errors.New("boom")
	}
	if jit != "jit:"+name {
		return errors.New("wrong jit config")
	}
	f.running[c.Name] = append(f.running[c.Name], name)
	return nil
}

func (f *fakeRuntime) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, name)
	for c, names := range f.running {
		for i, n := range names {
			if n == name {
				f.running[c] = append(names[:i:i], names[i+1:]...)
			}
		}
	}
	return nil
}

func (f *fakeRuntime) Running(context.Context) (map[string][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]string{}
	for c, names := range f.running {
		out[c] = append([]string(nil), names...)
	}
	return out, nil
}

func (f *fakeRuntime) count(class string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.running[class])
}

const hostJSON = `{"name":"test","reserveCpus":2,"classes":[
 {"name":"e2e","repo":"https://github.com/o/a","labels":["e2e-heavy"],"weight":4,"priority":4,"max":1,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"check","repo":"https://github.com/o/a","labels":["check"],"weight":1,"priority":6,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"docs","repo":"https://github.com/o/b","labels":["docs"],"weight":2,"priority":6,"agingMinutes":15,"runner":{"image":"i","command":["/run.sh"]}}]}`

func newTest(t *testing.T) (*Manager, *fakeRuntime, *time.Time) {
	t.Helper()
	return newTestHost(t, hostJSON)
}

func newTestHost(t *testing.T, hostJSON string) (*Manager, *fakeRuntime, *time.Time) {
	t.Helper()
	host, err := config.Parse([]byte(hostJSON))
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{running: map[string][]string{}}
	jit := func(_ context.Context, _, name string) (string, error) { return "jit:" + name, nil }
	m := New(host, capacity.Capacity{CPUs: 8, MemoryMB: 64000}, rt, jit, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	return m, rt, &now
}

func stats(assigned int) *scaleset.RunnerScaleSetStatistic {
	return &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: assigned}
}

// completed is the message of a job that finished on runner, with the jobs left assigned.
func completed(runner string, assigned int) *scaleset.RunnerScaleSetMessage {
	return &scaleset.RunnerScaleSetMessage{
		JobCompletedMessages: []*scaleset.JobCompleted{{RunnerName: runner, Result: "succeeded"}},
		Statistics:           stats(assigned),
	}
}

type noAcquire struct{ ids []int64 }

func (n *noAcquire) AcquireJobs(_ context.Context, ids []int64) ([]int64, error) {
	n.ids = append(n.ids, ids...)
	return ids, nil
}

func TestDemandOfTwoProjectsStaysInTheBudget(t *testing.T) {
	m, rt, _ := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(5))
	m.Statistics("docs", stats(2))
	m.schedule(ctx)
	// 6 units: check and docs share priority 6; check (registered first, same wait) gets 5,
	// then docs (2) no longer fits and reserves the rest.
	if got := rt.count("check")*1 + rt.count("docs")*2; got > 6 {
		t.Fatalf("used %d of 6", got)
	}
	if m.Status().Used.CPU > 6 {
		t.Fatalf("status used %+v", m.Status().Used)
	}
}

func TestCompletedJobFreesBudgetForTheNextClass(t *testing.T) {
	m, rt, _ := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(6))
	m.schedule(ctx)
	if rt.count("check") != 6 {
		t.Fatalf("want 6 checks, got %d", rt.count("check"))
	}
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	if rt.count("e2e") != 0 {
		t.Fatal("e2e started over budget")
	}
	sc := &ClassScaler{Manager: m, Class: "check", Acquirer: &noAcquire{}}
	for i, n := range rt.running["check"][:4] {
		_ = sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{
			JobCompletedMessages: []*scaleset.JobCompleted{{RunnerName: n}},
			Statistics:           stats(6 - i - 1),
		})
	}
	m.schedule(ctx)
	if rt.count("e2e") != 1 {
		t.Fatalf("e2e should start once 4 units are free, status %+v", m.Status())
	}
}

func TestScalerAcquiresJobsAndMarksBusy(t *testing.T) {
	m, rt, _ := newTest(t)
	ctx := context.Background()
	acq := &noAcquire{}
	sc := &ClassScaler{Manager: m, Class: "docs", Acquirer: acq}
	if err := sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 7}}},
		Statistics:           stats(1),
	}); err != nil {
		t.Fatal(err)
	}
	if len(acq.ids) != 1 || acq.ids[0] != 7 {
		t.Fatalf("acquired %v", acq.ids)
	}
	m.schedule(ctx)
	name := rt.running["docs"][0]
	_ = sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{JobStartedMessages: []*scaleset.JobStarted{{RunnerName: name}}})
	for _, c := range m.Status().Classes {
		if c.Name == "docs" && c.Busy != 1 {
			t.Fatalf("runner not busy: %+v", c)
		}
	}
}

func TestFailedStartGivesTheBudgetBack(t *testing.T) {
	m, rt, _ := newTest(t)
	rt.failRun = true
	m.Statistics("check", stats(2))
	m.schedule(context.Background())
	if st := m.Status(); st.Used.CPU != 0 {
		t.Fatalf("used %+v after failed starts", st.Used)
	}
}

func TestAdoptKeepsRunningContainersInTheBudget(t *testing.T) {
	m, rt, _ := newTest(t)
	rt.running["e2e"] = []string{"e2e-test-old"}
	if err := m.Adopt(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Statistics("check", stats(5))
	m.schedule(context.Background())
	if rt.count("check") != 2 {
		t.Fatalf("want 2 checks next to the adopted e2e, got %d", rt.count("check"))
	}
}

func TestReconcileDropsGoneAndSurplusIdleRunners(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(3))
	m.schedule(ctx)
	gone := rt.running["check"][0]
	_ = rt.Remove(ctx, gone)
	rt.removed = nil
	m.Statistics("check", stats(1)) // two jobs cancelled
	*now = now.Add(3 * time.Minute)
	m.reconcile(ctx)
	for _, c := range m.Status().Classes {
		if c.Name == "check" && c.Runners != 1 {
			t.Fatalf("want 1 runner left, got %+v", c)
		}
	}
	if len(rt.removed) != 1 {
		t.Fatalf("want one surplus idle runner removed, got %v", rt.removed)
	}
}

func TestStatusEndpoint(t *testing.T) {
	m, _, _ := newTest(t)
	m.Statistics("docs", stats(1))
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/status", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"docs"`) {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
}

func TestRunnerThatExitsWithoutAJobBacksOff(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(1))
	m.schedule(ctx)
	first := rt.running["check"][0]
	rt.running["check"] = nil // the container exits by itself at once (--rm)
	*now = now.Add(10 * time.Second)
	m.reconcile(ctx)
	m.schedule(ctx)
	c := classStatus(t, m, "check")
	if c.Runners != 0 || c.Failures != 1 || c.RetryAt == nil {
		t.Fatalf("want the dead runner dropped and one failure, got %+v", c)
	}
	if len(rt.running["check"]) != 0 {
		t.Fatalf("want no new runner while backing off, got %v", rt.running["check"])
	}
	*now = now.Add(31 * time.Second)
	m.schedule(ctx)
	if got := rt.running["check"]; len(got) != 1 || got[0] == first {
		t.Fatalf("want a new runner after the back-off, got %v", got)
	}
	m.JobStarted("check", rt.running["check"][0], Job{})
	if c := classStatus(t, m, "check"); c.Failures != 0 || c.RetryAt != nil {
		t.Fatalf("want the failures reset by a started job, got %+v", c)
	}
}

func TestRunnerThatFinishesLaterIsNoFailure(t *testing.T) {
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(1))
	m.schedule(ctx)
	rt.running["check"] = nil
	*now = now.Add(5 * time.Minute)
	m.reconcile(ctx)
	if c := classStatus(t, m, "check"); c.Runners != 0 || c.Failures != 0 {
		t.Fatalf("want the runner dropped without a failure, got %+v", c)
	}
}

func classStatus(t *testing.T, m *Manager, name string) ClassStatus {
	t.Helper()
	for _, c := range m.Status().Classes {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("class %s not in status", name)
	return ClassStatus{}
}

func TestStatusShowsTheMeasuredSpeed(t *testing.T) {
	m, _, now := newTest(t)
	if m.Status().Speed != nil || m.Speed() != nil {
		t.Fatal("a speed before any measurement")
	}
	m.SetSpeed(capacity.Speed{Score: 150, MeasuredAt: *now})
	if st := m.Status(); st.Speed == nil || st.Speed.Score != 150 {
		t.Fatalf("status: %+v", st.Speed)
	}
	if m.Busy() != 0 {
		t.Fatal("busy runners on a new node")
	}
}
