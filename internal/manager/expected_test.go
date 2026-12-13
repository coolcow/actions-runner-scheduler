package manager

import (
	"context"
	"testing"
	"time"

	"github.com/actions/scaleset"
)

// takenBack is the message GitHub sends when it takes a waiting job back: the job "completes"
// as cancelled without a runner, and the statistics no longer count it.
func takenBack(assigned int) *scaleset.RunnerScaleSetMessage {
	return &scaleset.RunnerScaleSetMessage{
		JobCompletedMessages: []*scaleset.JobCompleted{{Result: "canceled",
			JobMessageBase: scaleset.JobMessageBase{JobDisplayName: "e2e", RunnerRequestID: 7}}},
		Statistics: stats(assigned),
	}
}

// waitingE2E brings the host into the state of the report: three checks run and leave three of
// six units free, the e2e job (four units) waits and reserves, and one more check waits behind it.
func waitingE2E(t *testing.T) (*Manager, *fakeRuntime, *time.Time, *ClassScaler) {
	t.Helper()
	m, rt, now := newTest(t)
	ctx := context.Background()
	m.Statistics("check", stats(3))
	m.schedule(ctx)
	for _, n := range rt.running["check"] {
		m.JobStarted("check", n, Job{})
	}
	m.Statistics("e2e", stats(1))
	m.Statistics("check", stats(4))
	m.schedule(ctx)
	if rt.count("check") != 3 || rt.count("e2e") != 0 {
		t.Fatalf("setup: %d checks, %d e2e", rt.count("check"), rt.count("e2e"))
	}
	if h := classStatus(t, m, "check").Hold; h == nil || h.Reason != "reserved" || h.Blocker != "e2e" {
		t.Fatalf("setup: check hold %+v", h)
	}
	return m, rt, now, &ClassScaler{Manager: m, Class: "e2e", Acquirer: &noAcquire{}}
}

func TestJobTakenBackForAMomentKeepsItsReservation(t *testing.T) {
	m, rt, now, sc := waitingE2E(t)
	ctx := context.Background()
	since := *classStatus(t, m, "e2e").WaitingSince

	// After five minutes GitHub takes the job back …
	*now = now.Add(5 * time.Minute)
	if err := sc.Scale(ctx, takenBack(0)); err != nil {
		t.Fatal(err)
	}
	m.schedule(ctx)
	if rt.count("check") != 3 {
		t.Fatalf("a check took the room e2e waits for: %d checks", rt.count("check"))
	}
	e := classStatus(t, m, "e2e")
	if e.Expected != 1 || e.Waiting != 0 || e.WaitingSince == nil || !e.WaitingSince.Equal(since) {
		t.Fatalf("e2e while its job is away: %+v", e)
	}
	if h := classStatus(t, m, "check").Hold; h == nil || h.Reason != "reserved" || h.Blocker != "e2e" {
		t.Fatalf("check hold %+v", h)
	}
	// … the host still offers its place to the job, and takes no check instead …
	if got := m.JobCapacity("e2e"); got != 1 {
		t.Fatalf("capacity of e2e = %d, want 1 so that the job can return", got)
	}
	if got := m.JobCapacity("check"); got != 4 {
		t.Fatalf("capacity of check = %d, want only the 4 jobs it has", got)
	}
	// … and half a second later assigns it again: same place, same waiting time.
	*now = now.Add(500 * time.Millisecond)
	if err := sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 8}}},
		Statistics:           stats(1),
	}); err != nil {
		t.Fatal(err)
	}
	m.schedule(ctx)
	e = classStatus(t, m, "e2e")
	if e.Expected != 0 || e.Waiting != 1 || !e.WaitingSince.Equal(since) {
		t.Fatalf("e2e after the job returned: %+v", e)
	}
	if rt.count("check") != 3 {
		t.Fatalf("%d checks", rt.count("check"))
	}
	// One check finishes: e2e fits and starts, as if nothing had happened.
	check := &ClassScaler{Manager: m, Class: "check", Acquirer: &noAcquire{}}
	_ = check.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		JobCompletedMessages: []*scaleset.JobCompleted{{RunnerName: rt.running["check"][0], Result: "succeeded"}},
		Statistics:           stats(3),
	})
	m.schedule(ctx)
	if rt.count("e2e") != 1 {
		t.Fatalf("e2e did not start: %+v", m.Status())
	}
}

func TestCancelledWaitingJobFreesItsPlaceAfterTheGrace(t *testing.T) {
	m, rt, now, sc := waitingE2E(t)
	ctx := context.Background()
	_ = sc.Scale(ctx, takenBack(0))
	*now = now.Add(m.ReassignGrace - time.Second)
	m.schedule(ctx)
	if rt.count("check") != 3 {
		t.Fatalf("place given up before the grace was over: %d checks", rt.count("check"))
	}
	*now = now.Add(time.Second)
	m.schedule(ctx)
	if rt.count("check") != 4 {
		t.Fatalf("want the waiting check to start after the grace, got %d checks", rt.count("check"))
	}
	if e := classStatus(t, m, "e2e"); e.Expected != 0 || e.WaitingSince != nil {
		t.Fatalf("e2e after the grace: %+v", e)
	}
}

func TestPlaceIsKeptWhateverOrderTheMessagesComeIn(t *testing.T) {
	// The statistics alone, without the message about the job: the waiting job is gone.
	m, rt, _, _ := waitingE2E(t)
	m.Statistics("e2e", stats(0))
	m.schedule(context.Background())
	if e := classStatus(t, m, "e2e"); e.Expected != 1 || rt.count("check") != 3 {
		t.Fatalf("statistics first: %+v, %d checks", e, rt.count("check"))
	}
	// The message about the job first, the statistics later: nothing changes in between.
	m, rt, _, sc := waitingE2E(t)
	msg := takenBack(0)
	msg.Statistics = nil
	_ = sc.Scale(context.Background(), msg)
	m.schedule(context.Background())
	if e := classStatus(t, m, "e2e"); e.Expected != 0 || e.Waiting != 1 || rt.count("check") != 3 {
		t.Fatalf("job message first: %+v, %d checks", e, rt.count("check"))
	}
	m.Statistics("e2e", stats(0))
	m.schedule(context.Background())
	if e := classStatus(t, m, "e2e"); e.Expected != 1 || rt.count("check") != 3 {
		t.Fatalf("statistics later: %+v, %d checks", e, rt.count("check"))
	}
}

func TestFinishedJobsKeepNoPlace(t *testing.T) {
	// A runner finishes its job while another job of the class waits: nothing left, so no place
	// to keep, whichever of the two messages is read first.
	m, rt, _ := newTest(t)
	ctx := context.Background()
	m.Statistics("docs", stats(2))
	m.schedule(ctx)
	m.Statistics("docs", stats(4)) // two more wait: the budget (6) holds three docs runners
	m.schedule(ctx)
	if rt.count("docs") != 3 {
		t.Fatalf("setup: %d docs runners", rt.count("docs"))
	}
	sc := &ClassScaler{Manager: m, Class: "docs", Acquirer: &noAcquire{}}
	_ = sc.Scale(ctx, completed(rt.running["docs"][0], 3))
	if d := classStatus(t, m, "docs"); d.Expected != 0 {
		t.Fatalf("%+v", d)
	}
}

func TestJobThatEndsWithoutARunnerIsLoggedAsGone(t *testing.T) {
	m, _, _, sc := waitingE2E(t)
	_ = sc.Scale(context.Background(), takenBack(0))
	for _, e := range m.State().Events {
		if e.Kind == EventJobGone && e.Class == "e2e" && e.Result == "canceled" && e.Job != nil && e.Job.Name == "e2e" {
			return
		}
		if e.Kind == EventJobFinish {
			t.Fatalf("a job that never ran is logged as finished: %+v", e)
		}
	}
	t.Fatalf("no %s event: %+v", EventJobGone, m.State().Events)
}

func TestNoPlaceIsKeptForAJobThatHadARunner(t *testing.T) {
	// The job is cancelled while its runner starts: the runner stays for the grace time, but
	// there is no waiting place to keep.
	m, rt, _ := newTest(t)
	ctx := context.Background()
	m.Statistics("e2e", stats(1))
	m.schedule(ctx)
	if rt.count("e2e") != 1 {
		t.Fatal("setup")
	}
	sc := &ClassScaler{Manager: m, Class: "e2e", Acquirer: &noAcquire{}}
	_ = sc.Scale(ctx, takenBack(0))
	if e := classStatus(t, m, "e2e"); e.Expected != 0 {
		t.Fatalf("%+v", e)
	}
}

// A job that waited on another machine until GitHub took it back keeps its age here: the class
// ages from the job's queue time, not from the moment it arrived on this machine.
func TestJobFromAnotherMachineKeepsItsQueueTime(t *testing.T) {
	m, _, now := newTest(t)
	ctx := context.Background()
	sc := &ClassScaler{Manager: m, Class: "check", Acquirer: &noAcquire{}}
	queued := now.Add(-40 * time.Minute)
	if err := sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{
			RunnerRequestID: 9, QueueTime: queued}}},
		Statistics: stats(1),
	}); err != nil {
		t.Fatal(err)
	}
	c := classStatus(t, m, "check")
	if c.WaitingSince == nil || !c.WaitingSince.Equal(queued) {
		t.Fatalf("check waits since %v, want its queue time %v", c.WaitingSince, queued)
	}
	// Once it leaves and nothing waits any more, the next job starts its own clock.
	_ = sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		JobCompletedMessages: []*scaleset.JobCompleted{{Result: "canceled",
			JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 9}}},
		Statistics: stats(0),
	})
	*now = now.Add(m.ReassignGrace + time.Second)
	m.schedule(ctx)
	_ = sc.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 10}}},
		Statistics:           stats(1),
	})
	if c := classStatus(t, m, "check"); c.WaitingSince == nil || !c.WaitingSince.Equal(*now) {
		t.Fatalf("next job waits since %v, want now %v", c.WaitingSince, *now)
	}
}

// A queue time in the future (clock skew) never moves the waiting time ahead of now.
func TestQueueTimeAfterNowIsIgnored(t *testing.T) {
	m, _, now := newTest(t)
	sc := &ClassScaler{Manager: m, Class: "check", Acquirer: &noAcquire{}}
	_ = sc.Scale(context.Background(), &scaleset.RunnerScaleSetMessage{
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{
			RunnerRequestID: 11, QueueTime: now.Add(time.Minute)}}},
		Statistics: stats(1),
	})
	if c := classStatus(t, m, "check"); c.WaitingSince == nil || !c.WaitingSince.Equal(*now) {
		t.Fatalf("waiting since %v, want now %v", c.WaitingSince, *now)
	}
}
