// Package manager keeps the runners of one host within its budget: it collects the demand of every
// class (scale set) from the listeners, asks the planner what to start and starts runner
// containers (README.md).
package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/actions/scaleset"
	"github.com/coolcow/arsch/internal/actionscache"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/diskguard"
	"github.com/coolcow/arsch/internal/imagecache"
	"github.com/coolcow/arsch/internal/jobstats"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/plan"
	"github.com/coolcow/arsch/internal/update"
	"github.com/coolcow/arsch/internal/version"
)

// Runtime starts and removes runner containers (runtime.Docker in production).
type Runtime interface {
	Start(ctx context.Context, class config.Class, name, jitConfig string) error
	Remove(ctx context.Context, name string) error
	Running(ctx context.Context) (map[string][]string, error)
}

// JIT creates the one-time runner configuration for a runner name in a class's scale set.
type JIT func(ctx context.Context, class, runnerName string) (string, error)

// Release takes a runner's registration back at GitHub, which refuses while the runner has a
// job: busy true means the runner works and must be left alone. Only GitHub knows that for
// sure; the manager's own picture can be a message behind.
type Release func(ctx context.Context, class, runnerName string) (busy bool, err error)

type runner struct {
	busy bool
	// adopted: the runner was found running when the manager started. It counts as busy until a
	// message or GitHub (Release) says what it does.
	adopted bool
	started time.Time
	// ready is when its container was started (zero while the JIT config is fetched and
	// `docker run` runs); only from then on must it show up in `docker ps`.
	ready time.Time
	// job is the job the runner took (nil while idle or when adopted after a restart).
	job *Job
	// busySince is when it took the job.
	busySince time.Time
	// usage is the latest measurement of its container (nil before the first one).
	usage *Usage
	// ooms is the container's out-of-memory kill counter already in the decision log.
	ooms int64
	// leaving: the runner is idle and on its way out (retire); it still counts against the
	// budget, but no longer as idle.
	leaving bool
	// meter collects what it uses while it runs its job, for the job statistics.
	meter *jobstats.Meter
}

// goneRunner is a busy runner whose container went before GitHub said that its job ended: its
// job is kept in the statistics once the end arrives, or after goneKeep.
type goneRunner struct {
	r  *runner
	at time.Time
}

// goneKeep is how long a busy runner whose container went waits for the end of its job. GitHub
// reports the end of a job whose runner died only after some minutes.
const goneKeep = 15 * time.Minute

type classState struct {
	cfg          config.Class
	assigned     int
	runners      map[string]*runner
	waitingSince time.Time
	// available is the number of jobs GitHub holds for the scale set without offering them (the
	// host reported no capacity for them); demandSince is when that began. They let a class that
	// takes no job age and reserve like one that waits here.
	available   int
	demandSince time.Time
	// failures counts runners in a row that did not start or exited before they took a job
	// (broken image or command); while retryAt lies ahead, the class starts no runner.
	failures int
	retryAt  time.Time
	// expected counts the jobs GitHub took back while they waited here; until expectedUntil the
	// class keeps its place for them (plan.ClassState.Expected).
	expected      int
	expectedUntil time.Time
	// queued holds when each job offered to this class entered GitHub's queue (by runner
	// request ID), until it starts or leaves. A job GitHub takes back and offers to another
	// machine keeps its queue time there, so aging counts from that time and does not start
	// anew with every reassignment.
	queued map[int64]time.Time
	// offline is set while the class's listener has no session with GitHub.
	offline *Offline
	// hold is why the class keeps waiting jobs after the last planning round; nil when none wait.
	hold *plan.Hold
	// gone holds busy runners whose container went before their job's end was reported.
	gone map[string]goneRunner
}

func (s *classState) waiting() int { return max(0, s.assigned-len(s.runners)) }

// Offline says that a class's listener does not reach GitHub: no job arrives for the class.
type Offline struct {
	Since time.Time `json:"since"`
	// Reason is a short cause without details (the details are in the scheduler's log); empty
	// while the first connection is still being set up.
	Reason string `json:"reason,omitempty"`
}

// Manager is safe for concurrent use by the listeners of all classes.
type Manager struct {
	host *config.Host
	cap  capacity.Capacity
	// full is the budget without external load; budget is what is left beside it now.
	full     plan.Budget
	budget   plan.Budget
	external *externalLoad
	skipped  map[string]string
	rt       Runtime
	jit      JIT
	log      *slog.Logger
	now      func() time.Time
	mu       sync.Mutex
	classes  map[string]*classState
	order    []string
	kick     chan struct{}
	changed  chan struct{}
	events   []Event
	// speed is the node's measured speed of one core, nil until measured (watchSpeed in main).
	speed *capacity.Speed
	// overrides is the last override file read; its entries apply until they end.
	overrides override.File
	// overridden holds the override IDs active per class at the last planning, for the log.
	overridden map[string][]string
	// starting counts the runner starts still under way; Run waits for them before it returns.
	starting sync.WaitGroup
	// slots bounds how many runners start at the same time.
	slots chan struct{}
	// beat is when the scheduling loop last ran (Unix nanoseconds), for the health check.
	beat atomic.Int64
	// StartGrace is how long an idle runner beyond the demand may wait for a job before it is
	// removed (the job it was started for was cancelled).
	StartGrace time.Duration
	// FailFast is the lifetime below which a runner that exits without a job counts as a failed
	// start; failed starts back off from RetryBase, doubling up to RetryMax.
	FailFast  time.Duration
	RetryBase time.Duration
	RetryMax  time.Duration
	// ReassignGrace is how long a class keeps the place of a job GitHub took back while it
	// waited here: GitHub does that after about five minutes and assigns the job anew within a
	// second, and a job that was cancelled instead frees its place when the time is over.
	ReassignGrace time.Duration
	// StartTimeout bounds one runner start (registration and `docker run`, which may pull the
	// image); StopGrace is how long Run waits for starts under way when it stops.
	StartTimeout time.Duration
	StopGrace    time.Duration
	// CacheStats, when set, is the state of the node's Actions cache for the status.
	CacheStats func() actionscache.Stats
	// ImageCacheStats, when set, is the state of the node's image cache for the status.
	ImageCacheStats func() imagecache.Stats
	// DiskStats, when set, is the state of the node's disk guard for the status.
	DiskStats func() diskguard.Stats
	// Release, when set, is asked before an idle runner is removed, so a runner that took a job
	// in the same moment is never stopped. Set it before Run.
	Release Release
	// Coordinated names the classes whose jobs come from the coordinator instead of
	// GitHub. A job the coordinator takes away from such a class went to another machine for
	// sure, so the class keeps no place for it (ReassignGrace). Set it before Run.
	Coordinated map[string]bool
	// Jobs, when set, keeps every finished job with what its runner used (package jobstats),
	// and the status sums them up per class. Set it before Run.
	Jobs *jobstats.Store
	// DaemonName, when set, names the Docker daemon container of a runner (runner.docker), so
	// the job statistics count it with the runner. Set it before Run.
	DaemonName func(runner string) string
}

// maxStarts is how many runners start at the same time; more wait their turn.
const maxStarts = 4

// New creates a manager for the host with the capacity it measured. Classes the host cannot run
// (missing feature, too big for the budget) are left out and listed in Status.
func New(host *config.Host, c capacity.Capacity, rt Runtime, jit JIT, log *slog.Logger) *Manager {
	offered, skipped := host.Offer(c)
	m := &Manager{host: host, cap: c, full: host.Budget(c), budget: host.Budget(c), skipped: skipped, rt: rt, jit: jit, log: log,
		now: time.Now, classes: map[string]*classState{}, kick: make(chan struct{}, 1), changed: make(chan struct{}, 1), slots: make(chan struct{}, maxStarts),
		StartGrace: 2 * time.Minute, FailFast: time.Minute, RetryBase: 30 * time.Second, RetryMax: 10 * time.Minute,
		ReassignGrace: 30 * time.Second, StartTimeout: 15 * time.Minute, StopGrace: 8 * time.Second}
	for name, why := range skipped {
		log.Info("class not offered on this host", "class", name, "reason", why)
	}
	for _, c := range offered {
		m.classes[c.Name] = &classState{cfg: c, runners: map[string]*runner{}, offline: &Offline{Since: m.now()}}
		m.order = append(m.order, c.Name)
	}
	return m
}

func (m *Manager) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Adopt counts the manager's containers that already run (after a restart of the manager) as
// busy runners, so they keep their share of the budget until they finish. Nothing is stopped: an
// adopted runner that turns out to have no job is removed only after GitHub confirmed it
// (Release).
func (m *Manager) Adopt(ctx context.Context) error {
	running, err := m.rt.Running(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for class, names := range running {
		s, ok := m.classes[class]
		if !ok {
			m.log.Warn("container of an unknown class keeps running", "class", class, "containers", names)
			continue
		}
		for _, n := range names {
			s.runners[n] = &runner{busy: true, adopted: true, started: m.now(), ready: m.now()}
			m.log.Info("adopted running runner", "class", class, "runner", n)
		}
	}
	return nil
}

// JobStart says that a runner took a job; JobEnd that a job ended, on Runner or, with an empty
// Runner, without ever having had one (cancelled while it waited, or taken back by GitHub).
type JobStart struct {
	Runner string
	Job    Job
	// Request is GitHub's runner request ID of the job (0 when unknown).
	Request int64
}

// JobEnd is the end of a job (see JobStart).
type JobEnd struct {
	Runner string
	Job    Job
	Result string
	// Request is GitHub's runner request ID of the job (0 when unknown).
	Request int64
}

// JobQueued is a job GitHub offered to a class, with the time it entered GitHub's queue.
type JobQueued struct {
	Request  int64
	QueuedAt time.Time
}

// Message takes one message of GitHub about a class: the jobs that started and ended, and the
// statistics that count them. It is applied in one step, so the planner never sees half of it
// (a finished runner already gone, its job still counted), and the containers of the finished
// runners are removed.
func (m *Manager) Message(ctx context.Context, class string, started []JobStart, ended []JobEnd, st *scaleset.RunnerScaleSetStatistic) {
	for _, name := range m.apply(class, started, ended, st) {
		// The ephemeral runner exits by itself (--rm); this only catches one that hangs.
		if err := m.rt.Remove(ctx, name); err != nil {
			m.log.Warn("remove finished runner", "runner", name, "error", err)
		}
	}
	m.wake()
}

// Statistics records the demand GitHub reports for a class.
func (m *Manager) Statistics(class string, st *scaleset.RunnerScaleSetStatistic) {
	if st != nil {
		m.Message(context.Background(), class, nil, nil, st)
	}
}

// JobStarted marks a runner busy with the job it took.
func (m *Manager) JobStarted(class, runnerName string, job Job) {
	m.apply(class, []JobStart{{Runner: runnerName, Job: job}}, nil, nil)
}

// JobCompleted removes the runner of a finished job and frees its budget.
func (m *Manager) JobCompleted(ctx context.Context, class, runnerName string, job Job, result string) {
	m.Message(ctx, class, nil, []JobEnd{{Runner: runnerName, Job: job, Result: result}}, nil)
}

// Queued records when the jobs GitHub offers to a class entered its queue, so the class ages
// from that time (see classState.queued).
func (m *Manager) Queued(class string, jobs []JobQueued) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.classes[class]
	if !ok {
		return
	}
	now := m.now()
	for id, t := range s.queued {
		// A job whose start or end was never reported must not age the class for good.
		if now.Sub(t) > queuedForget {
			delete(s.queued, id)
		}
	}
	for _, j := range jobs {
		if j.Request == 0 || j.QueuedAt.IsZero() {
			continue
		}
		if s.queued == nil {
			s.queued = map[int64]time.Time{}
		}
		s.queued[j.Request] = j.QueuedAt
	}
	// The statistics that count the jobs as waiting usually come with the same message and
	// update the waiting time then; a class that already waits takes the older time now.
	if s.waiting() > 0 {
		m.updateWaiting(s)
	}
}

// queuedForget is how long a job's queue time is kept without news of its start or end.
const queuedForget = 24 * time.Hour

// apply changes the state by one message and returns the finished runners whose containers can
// go.
func (m *Manager) apply(class string, started []JobStart, ended []JobEnd, st *scaleset.RunnerScaleSetStatistic) (finished []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.classes[class]
	if !ok {
		for _, j := range ended {
			if j.Runner != "" {
				finished = append(finished, j.Runner)
			}
		}
		return finished
	}
	waiting := s.waiting()
	for _, j := range started {
		delete(s.queued, j.Request)
		job := j.Job
		m.record(Event{Kind: EventJobStart, Class: class, Runner: j.Runner, Job: &job})
		if r, ok := s.runners[j.Runner]; ok {
			r.busy, r.adopted, r.job, r.busySince = true, false, &job, m.now()
		} else {
			m.log.Warn("job started on a runner the manager does not know", "class", class, "runner", j.Runner)
		}
		s.failures, s.retryAt = 0, time.Time{}
	}
	for _, j := range ended {
		delete(s.queued, j.Request)
		job := j.Job
		if j.Runner == "" {
			// It never ran here; the statistics below say that it left.
			m.record(Event{Kind: EventJobGone, Class: class, Job: &job, Result: j.Result})
			continue
		}
		m.record(Event{Kind: EventJobFinish, Class: class, Runner: j.Runner, Job: &job, Result: j.Result})
		if r, ok := s.runners[j.Runner]; ok {
			m.keep(s, r, m.now(), j.Result)
		} else if g, ok := s.gone[j.Runner]; ok {
			m.keep(s, g.r, g.at, j.Result)
			delete(s.gone, j.Runner)
		}
		delete(s.runners, j.Runner)
		finished = append(finished, j.Runner)
	}
	if st != nil {
		// What the last statistics counted, less the jobs that ended on a runner since: any
		// further change is a job that came (new, or back) or left without a runner.
		base := s.assigned - len(finished)
		s.assigned = st.TotalAssignedJobs
		switch change := s.assigned - base; {
		case change > 0:
			s.expected = max(0, s.expected-change)
		case change < 0:
			if gone := min(-change, waiting); gone > 0 {
				m.expect(s, gone)
			}
		}
		s.available = st.TotalAvailableJobs
		switch {
		case s.available == 0:
			s.demandSince = time.Time{}
		case s.demandSince.IsZero():
			s.demandSince = m.now()
		}
	}
	m.updateWaiting(s)
	return finished
}

// updateWaiting keeps waitingSince in step with the jobs without a runner. While the class
// expects a job back, the time keeps running, so the job returns to its old place in the queue.
//
// When GitHub told the queue times of the waiting jobs, the time runs from the oldest of them
// (never later than now): a job that already waited on another machine, which GitHub took back
// after five minutes without a free runner there, keeps its age here. Without that, a class
// whose jobs move between machines never waited long enough anywhere to gain a level, and a
// reserving class kept it behind for good (10.12.2026: checks behind e2e on two machines).
func (m *Manager) updateWaiting(s *classState) {
	switch {
	case s.waiting() > 0:
		now := m.now()
		if s.waitingSince.IsZero() {
			s.waitingSince = now
		}
		for _, t := range s.queued {
			if t.Before(s.waitingSince) && !t.After(now) {
				s.waitingSince = t
			}
		}
	case s.expected == 0:
		s.waitingSince = time.Time{}
	}
}

// expect keeps the class's place for n jobs that left while they waited here, without ever
// having a runner. Such a job was cancelled, or GitHub took it back to assign it anew: it does
// that after about five minutes of waiting and follows with a new assignment within a second.
// The two look the same, so the place is kept for ReassignGrace; without that, a less urgent
// class would take the room in the gap and the job would wait once more behind it. The caller
// holds m.mu.
func (m *Manager) expect(s *classState, n int) {
	if m.Coordinated[s.cfg.Name] {
		return
	}
	s.expected = min(s.expected+n, m.maxRunners(s.cfg))
	s.expectedUntil = m.now().Add(m.ReassignGrace)
	// Plan again when the grace is over, so the classes behind do not wait for a kick.
	time.AfterFunc(m.ReassignGrace+time.Second, m.wake)
}

// expire ends the wait for jobs GitHub took back and did not assign again (they were cancelled);
// the caller holds m.mu.
func (m *Manager) expire(s *classState) {
	if s.expected > 0 && !m.now().Before(s.expectedUntil) {
		s.expected = 0
		m.updateWaiting(s)
	}
}

// Run starts runners whenever the demand changes, and reconciles with Docker every interval.
// When ctx ends, it gives the starts under way a moment to finish and returns.
func (m *Manager) Run(ctx context.Context, interval time.Duration) error {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		m.beat.Store(time.Now().UnixNano())
		m.plan(ctx)
		select {
		case <-ctx.Done():
			done := make(chan struct{})
			go func() {
				m.starting.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(m.StopGrace):
				m.log.Warn("stopping while runners are still starting; the next start adopts them")
			}
			return ctx.Err()
		case <-m.kick:
		case <-tick.C:
			m.reconcile(ctx)
		}
	}
}

// Healthy reports whether the scheduling loop ran within the last two minutes (GET /healthz).
// Before Run has started it counts as healthy.
func (m *Manager) Healthy() bool {
	last := m.beat.Load()
	return last == 0 || time.Since(time.Unix(0, last)) < 2*time.Minute
}

// schedule plans and waits until the runners it started are up (or failed).
func (m *Manager) schedule(ctx context.Context) {
	m.plan(ctx)
	m.starting.Wait()
}

// plan asks the planner and starts the runners. The runners are entered into the state before
// they start, so they count against the budget at once. The starts themselves run beside the
// planning, at most maxStarts at a time: a `docker run` that has to pull an image takes minutes,
// and the other classes must not wait for it.
func (m *Manager) plan(ctx context.Context) {
	type pending struct {
		class config.Class
		name  string
	}
	var todo []pending
	var out []pending
	m.mu.Lock()
	states := m.planStates()
	d := plan.Explain(m.budget, states, m.now())
	m.explain(d)
	add := func(starts []plan.Start, reason string) {
		for _, st := range starts {
			s := m.classes[st.Name]
			m.record(Event{Kind: EventStart, Class: st.Name, Count: st.Count, Reason: reason})
			for range st.Count {
				name := m.host.ScaleSetName(s.cfg) + "-" + suffix()
				s.runners[name] = &runner{started: m.now()}
				todo = append(todo, pending{s.cfg, name})
			}
			m.updateWaiting(s)
		}
	}
	add(d.Starts, "")
	add(d.Warm, ReasonWarm)
	for _, r := range d.Retire {
		s := m.classes[r.Name]
		names := m.idleRunners(s, r.Count)
		if len(names) > 0 {
			m.record(Event{Kind: EventRetire, Class: r.Name, Count: len(names), Reason: r.Reason, Blocker: r.For})
		}
		for _, n := range names {
			s.runners[n].leaving = true
			out = append(out, pending{s.cfg, n})
		}
	}
	m.mu.Unlock()

	for _, p := range out {
		m.starting.Add(1)
		go func() {
			defer m.starting.Done()
			m.retire(ctx, p.class.Name, p.name)
			m.wake()
		}()
	}

	for _, p := range todo {
		m.starting.Add(1)
		go func() {
			defer m.starting.Done()
			m.slots <- struct{}{}
			defer func() { <-m.slots }()
			m.launch(ctx, p.class, p.name)
		}()
	}
}

// launch starts one runner the planner entered into the state. A start that fails gives the
// budget back and makes the class back off, like a runner that exits at once: both mean the
// class cannot start runners right now (image missing, Docker or GitHub in trouble).
func (m *Manager) launch(ctx context.Context, class config.Class, name string) {
	// A start under way is finished even when the manager stops: half a start would leave a
	// registered runner without a container, or a container that was created and never ran.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.StartTimeout)
	defer cancel()
	registered, err := m.start(ctx, class, name)
	m.mu.Lock()
	s := m.classes[class.Name]
	if err == nil {
		if r, ok := s.runners[name]; ok {
			r.ready = m.now()
		}
		m.mu.Unlock()
		m.log.Info("runner started", "class", class.Name, "runner", name)
		return
	}
	delete(s.runners, name)
	wait := m.fail(s, name, m.now(), BackoffStart)
	m.updateWaiting(s)
	failures := s.failures
	m.mu.Unlock()
	m.log.Error("runner start failed; check image and command of the class, Docker and the token",
		"class", class.Name, "runner", name, "error", err, "failures", failures, "retryIn", wait.String())
	if registered && m.Release != nil {
		// GitHub knows the runner, but it has no container: take the registration back.
		if _, err := m.Release(ctx, class.Name, name); err != nil {
			m.log.Warn("registration of the failed runner not removed", "runner", name, "error", err)
		}
	}
	m.wake()
}

// start registers the runner and starts its container; registered says whether GitHub knows it.
func (m *Manager) start(ctx context.Context, class config.Class, name string) (registered bool, err error) {
	jit, err := m.jit(ctx, class.Name, name)
	if err != nil {
		return false, err
	}
	return true, m.rt.Start(ctx, class, name, jit)
}

// fail counts a failed start of the class and sets when it may try again; it returns how long
// that is from at. Several runners of one round that fail together count once. The caller holds
// m.mu.
func (m *Manager) fail(s *classState, runnerName string, at time.Time, reason string) time.Duration {
	if at.Before(s.retryAt) {
		return s.retryAt.Sub(at)
	}
	s.failures++
	wait := min(m.RetryBase<<min(s.failures-1, 20), m.RetryMax)
	s.retryAt = at.Add(wait)
	m.record(Event{Kind: EventBackoff, Class: s.cfg.Name, Runner: runnerName, Count: s.failures, Reason: reason})
	return wait
}

// explain keeps the reason why each class waits and logs it when it changes; the caller holds
// m.mu. A class backing off after failed starts is hidden from the planner, so its reason is
// added here.
func (m *Manager) explain(d plan.Decision) {
	holds := map[string]plan.Hold{}
	for _, h := range d.Holds {
		holds[h.Name] = h
	}
	for _, n := range m.order {
		s := m.classes[n]
		h, ok := holds[n]
		if !ok && m.now().Before(s.retryAt) && s.waiting() > 0 {
			h, ok = plan.Hold{Name: n, Waiting: s.waiting(), Effective: s.cfg.Priority, Reason: ReasonBackoff}, true
		}
		if !ok {
			s.hold = nil
			continue
		}
		if s.hold == nil || s.hold.Reason != h.Reason || s.hold.Blocker != h.Blocker {
			m.record(Event{Kind: EventHold, Class: n, Count: h.Waiting, Reason: h.Reason, Blocker: h.Blocker})
		}
		s.hold = &h
	}
}

func (m *Manager) planStates() []plan.ClassState {
	states := make([]plan.ClassState, 0, len(m.order))
	active := m.overrides.Active(m.now())
	if m.overridden == nil {
		m.overridden = map[string][]string{}
	}
	for _, n := range m.order {
		s := m.classes[n]
		m.expire(s)
		pc, ids := override.Apply(s.cfg.PlanClass(), override.RepoOf(s.cfg.Repo), m.host.Name, active)
		m.logOverrides(n, ids)
		assigned, expected := s.assigned, s.expected
		if m.now().Before(s.retryAt) {
			// Backing off after failed starts: no new runner for this class until retryAt, and
			// no place kept for it either.
			assigned, expected = min(assigned, len(s.runners)), 0
		}
		since := s.waitingSince
		if since.IsZero() {
			since = s.demandSince
		}
		if !m.warmAllowed(s) || !m.mayRegister(s) {
			pc.Warm = 0
		}
		leaving := 0
		for _, r := range s.runners {
			if r.leaving {
				leaving++
			}
		}
		states = append(states, plan.ClassState{
			Class: pc, Assigned: assigned, Runners: len(s.runners), Expected: expected, WaitingSince: since, Leaving: leaving,
		})
	}
	return states
}

func (m *Manager) logOverrides(class string, ids []string) {
	old := m.overridden[class]
	for _, id := range ids {
		if !slices.Contains(old, id) {
			m.record(Event{Kind: EventOverride, Class: class, Reason: id, Result: "on"})
		}
	}
	for _, id := range old {
		if !slices.Contains(ids, id) {
			m.record(Event{Kind: EventOverride, Class: class, Reason: id, Result: "off"})
		}
	}
	m.overridden[class] = ids
}

// SetOverrides replaces the priority overrides (package override) and plans again.
func (m *Manager) SetOverrides(f override.File) {
	m.mu.Lock()
	m.overrides = f
	m.mu.Unlock()
	m.wake()
}

// reconcile drops runners whose container is gone (finished or crashed). A container that was
// started before the `docker ps` snapshot and is missing from it is gone, so no grace is needed.
// A runner that exits quickly without a job is a failed start and makes its class back off.
func (m *Manager) reconcile(ctx context.Context) {
	snapshot := m.now()
	running, err := m.rt.Running(ctx)
	if err != nil {
		m.log.Warn("reconcile", "error", err)
		return
	}
	alive := map[string]bool{}
	for _, names := range running {
		for _, n := range names {
			alive[n] = true
		}
	}
	type idle struct{ class, name string }
	var surplus []idle
	gone := false
	m.mu.Lock()
	for _, s := range m.classes {
		for n, r := range s.runners {
			if alive[n] || r.ready.IsZero() || !r.ready.Before(snapshot) {
				continue
			}
			delete(s.runners, n)
			gone = true
			if r.busy && r.job != nil && m.Jobs != nil {
				if s.gone == nil {
					s.gone = map[string]goneRunner{}
				}
				s.gone[n] = goneRunner{r, snapshot}
			}
			if r.busy || snapshot.Sub(r.ready) >= m.FailFast {
				m.log.Info("runner container gone", "class", s.cfg.Name, "runner", n)
				continue
			}
			wait := m.fail(s, n, snapshot, BackoffExit)
			m.log.Error("runner exited before it took a job; check image and command of the class",
				"class", s.cfg.Name, "runner", n, "failures", s.failures, "retryIn", wait.String())
		}
		for n, g := range s.gone {
			if snapshot.Sub(g.at) > goneKeep {
				m.keep(s, g.r, g.at, "")
				delete(s.gone, n)
			}
		}
		// A job that was cancelled before its runner took it leaves an idle runner behind that
		// would hold budget forever. Idle runners older than the grace time beyond the demand go;
		// so do adopted ones, once GitHub can say that they have no job.
		// Warm runners stay, as many as the class keeps now; an adopted runner is not one of
		// them before GitHub said that it has no job.
		over := len(s.runners) - s.assigned - m.keepWarm(s)
		if m.Release != nil {
			adopted := 0
			for _, r := range s.runners {
				if r.adopted {
					adopted++
				}
			}
			over = max(over, min(adopted, len(s.runners)-s.assigned))
		}
		// Adopted runners first: GitHub has yet to say whether they have a job, and a warm
		// runner the class keeps stays.
		for _, adopted := range []bool{true, false} {
			for n, r := range s.runners {
				if over <= 0 {
					break
				}
				idleNow := !r.busy || r.adopted && m.Release != nil
				if r.adopted == adopted && idleNow && !r.leaving && !r.ready.IsZero() && m.now().Sub(r.started) > m.StartGrace {
					r.leaving = true
					surplus = append(surplus, idle{s.cfg.Name, n})
					over--
				}
			}
		}
		m.updateWaiting(s)
	}
	m.mu.Unlock()
	removed := false
	for _, r := range surplus {
		removed = m.retire(ctx, r.class, r.name) || removed
	}
	if gone || removed {
		m.wake()
	}
}

// retire removes an idle runner nobody needs. It first takes the runner's registration back at
// GitHub (Release): GitHub refuses while the runner has a job, and a runner without a
// registration can no longer get one, so the container that is removed afterwards is idle for
// sure. A runner that turns out to be busy stays, and so does one GitHub cannot be asked about;
// the next round tries again. It reports whether the runner is gone.
func (m *Manager) retire(ctx context.Context, class, name string) bool {
	log := m.log.With("class", class, "runner", name)
	if m.Release != nil {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		busy, err := m.Release(rctx, class, name)
		cancel()
		if err != nil {
			log.Warn("idle runner kept: GitHub did not say whether it has a job", "error", err)
			m.mu.Lock()
			if r, ok := m.classes[class].runners[name]; ok {
				r.leaving = false
			}
			m.mu.Unlock()
			return false
		}
		if busy {
			m.mu.Lock()
			if r, ok := m.classes[class].runners[name]; ok {
				if !r.busy || r.busySince.IsZero() {
					r.busySince = m.now()
				}
				r.busy, r.adopted, r.leaving = true, false, false
			}
			m.mu.Unlock()
			log.Info("runner has a job after all, kept")
			return false
		}
	}
	m.mu.Lock()
	s := m.classes[class]
	delete(s.runners, name)
	m.updateWaiting(s)
	m.mu.Unlock()
	log.Info("idle runner without a job removed")
	if err := m.rt.Remove(ctx, name); err != nil {
		log.Warn("remove idle runner", "error", err)
	}
	return true
}

// keep adds the job a runner ran to the job statistics, ended at end; the caller holds m.mu.
func (m *Manager) keep(s *classState, r *runner, end time.Time, result string) {
	if m.Jobs == nil || r.job == nil || r.busySince.IsZero() {
		return
	}
	rec := jobstats.Record{Class: s.cfg.Name, Repo: r.job.Repo, Job: r.job.Name, RunID: r.job.RunID, Queued: r.job.QueuedAt,
		Started: r.busySince, Ended: end, Result: result}
	r.meter.Fill(&rec)
	if err := m.Jobs.Add(rec); err != nil {
		m.log.Warn("job statistics not kept", "error", err)
	}
}

// ReasonWarm marks the start of warm runners in the decision log (EventStart).
const ReasonWarm = "warm"

// warmAllowed reports whether the class may keep warm runners now: it has some, the node takes
// jobs (its schedule) and the class does not back off after failed starts. The caller holds m.mu.
func (m *Manager) warmAllowed(s *classState) bool {
	return s.cfg.Warm > 0 && m.host.Schedule.Open(m.now()) && !m.now().Before(s.retryAt)
}

// mayRegister reports whether a new warm runner of the class can be registered now. A
// coordinated class registers its runners through the coordinator, which refuses them until it
// took the class from this node (Manager.Connected): right after the node started, before its
// first answer, or while the coordinator refuses the class. Such a start would fail and make the
// class back off; warm runners that run stay. The caller holds m.mu.
func (m *Manager) mayRegister(s *classState) bool {
	return !m.Coordinated[s.cfg.Name] || s.offline == nil
}

// keepWarm is how many idle runners the class keeps now; the caller holds m.mu.
func (m *Manager) keepWarm(s *classState) int {
	if !m.warmAllowed(s) {
		return 0
	}
	pc, _ := override.Apply(s.cfg.PlanClass(), override.RepoOf(s.cfg.Repo), m.host.Name, m.overrides.Active(m.now()))
	if pc.Paused {
		return 0
	}
	return s.cfg.Warm
}

// idleRunners picks up to n idle runners of a class to retire, the oldest first. A runner that
// is still starting is not one of them. The caller holds m.mu.
func (m *Manager) idleRunners(s *classState, n int) []string {
	var names []string
	for name, r := range s.runners {
		if !r.busy && !r.adopted && !r.leaving && !r.ready.IsZero() {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return s.runners[names[i]].started.Before(s.runners[names[j]].started) })
	return names[:min(n, len(names))]
}

// Connected records that the class's listener has a session with GitHub.
func (m *Manager) Connected(class string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.classes[class]; ok {
		s.offline = nil
	}
}

// Disconnected records that the class's listener lost GitHub. reason is a short cause for the
// status and the overview page, without details that belong only into the log.
func (m *Manager) Disconnected(class, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.classes[class]; ok {
		if s.offline == nil {
			s.offline = &Offline{Since: m.now()}
		}
		s.offline.Reason = reason
	}
}

// Status is the JSON answer of GET /status.
type Status struct {
	Host string `json:"host"`
	// Lifetime is permanent (silence is a fault) or temporary (comes and goes).
	Lifetime string `json:"lifetime"`
	// Version of the scheduler on this host; SchedulerVersion is the last commit that changed the
	// scheduler itself (not the overview page), empty when the build did not say.
	Version          string `json:"version"`
	SchedulerVersion string `json:"schedulerVersion,omitempty"`
	// Accepting says whether the host takes new jobs now (its schedule); Until is when that
	// changes, nil without a schedule.
	Accepting bool              `json:"accepting"`
	Until     *time.Time        `json:"until,omitempty"`
	Capacity  capacity.Capacity `json:"capacity"`
	// Speed is the measured speed of one core, nil until the node was quiet enough to measure it.
	Speed  *capacity.Speed `json:"speed,omitempty"`
	Budget plan.Budget     `json:"budget"`
	// External is the load outside the runners the budget leaves room for (nil when not counted).
	External *plan.Budget `json:"external,omitempty"`
	Used     plan.Budget  `json:"used"`
	// ActionsCache is the node's own Actions cache, nil when it has none (docs/actions-cache.md).
	ActionsCache *actionscache.Stats `json:"actionsCache,omitempty"`
	// ImageCache is the node's own image cache for the Docker daemons of its jobs, nil when it
	// has none (docs/configuration.md "Image cache").
	ImageCache *imagecache.Stats `json:"imageCache,omitempty"`
	// Disk is the disk of Docker's data as the node's disk guard sees it, nil when the guard is
	// off (docs/disk-guard.md).
	Disk    *diskguard.Stats  `json:"disk,omitempty"`
	Classes []ClassStatus     `json:"classes"`
	Skipped map[string]string `json:"skipped,omitempty"`
	// Overrides are the priority overrides in force now (package override).
	Overrides []override.Override `json:"overrides,omitempty"`
}

// ClassStatus is one class in Status.
type ClassStatus struct {
	Name   string `json:"name"`
	Repo   string `json:"repo"` // owner/repo
	Weight int    `json:"weight"`
	// MemoryMB is the memory reserved per runner.
	MemoryMB int `json:"memoryMB,omitempty"`
	// Hardening says how the runners are hardened (config.Runner.HardeningSummary).
	Hardening string `json:"hardening,omitempty"`
	// Docker is the mode of the runners' own Docker daemon (config.Runner.DockerSummary):
	// rootless or privileged; empty without one.
	Docker string `json:"docker,omitempty"`
	// Priority is the priority in force, with overrides; ConfiguredPriority is set when an
	// override changed it.
	Priority           int  `json:"priority"`
	ConfiguredPriority *int `json:"configuredPriority,omitempty"`
	Exclusive          bool `json:"exclusive,omitempty"`
	// Warm is how many idle runners the class keeps for jobs to come (config.Class.Warm); Idle
	// is how many runners wait for a job now, without those on their way out.
	Warm int `json:"warm,omitempty"`
	Idle int `json:"idle,omitempty"`
	// Paused: an override pauses the class on this host; it starts no new runner.
	Paused bool `json:"paused,omitempty"`
	// Coordinated: the class takes its jobs from the coordinator (Manager.Coordinated).
	Coordinated bool `json:"coordinated,omitempty"`
	// ActionsCache: the class's runners use the node's Actions cache.
	ActionsCache bool     `json:"actionsCache,omitempty"`
	Overrides    []string `json:"overrides,omitempty"`
	Assigned     int      `json:"assigned"`
	Runners      int      `json:"runners"`
	Busy         int      `json:"busy"`
	Waiting      int      `json:"waiting"`
	// Available is the number of jobs GitHub holds for this class without offering them here.
	Available int `json:"available,omitempty"`
	// Expected is the number of jobs GitHub took back while they waited here and whose place
	// the class still keeps (Manager.ReassignGrace).
	Expected     int        `json:"expected,omitempty"`
	WaitingSince *time.Time `json:"waitingSince,omitempty"`
	// Failures counts failed runner starts in a row; no new runner before RetryAt.
	Failures int        `json:"failures,omitempty"`
	RetryAt  *time.Time `json:"retryAt,omitempty"`
	// Offline is set while the class's listener does not reach GitHub, so no job arrives for
	// it: an expired token, a repository the token cannot see, a network fault.
	Offline *Offline `json:"offline,omitempty"`
	// Hold says why waiting jobs get no runner (plan.Reason* or ReasonBackoff); nil when none wait.
	Hold *plan.Hold `json:"hold,omitempty"`
	// RunnerList holds the runners of the class with their jobs.
	RunnerList []RunnerStatus `json:"runnerList,omitempty"`
	// JobStats sums up the jobs of the class the node kept, with a suggested reservation; nil
	// before the first job ended (docs/job-statistics.md).
	JobStats *jobstats.Summary `json:"jobStats,omitempty"`
}

// RunnerStatus is one runner in ClassStatus.
type RunnerStatus struct {
	Name      string     `json:"name"`
	Started   time.Time  `json:"started"`
	Busy      bool       `json:"busy"`
	BusySince *time.Time `json:"busySince,omitempty"`
	Job       *Job       `json:"job,omitempty"`
	Usage     *Usage     `json:"usage,omitempty"`
}

// State is the JSON answer of GET /api/state: the status plus the decision log, newest last.
type State struct {
	Status
	Time   time.Time `json:"time"`
	Events []Event   `json:"events,omitempty"`
	// Leaving is set on the last report before the manager stops, so the overview shows the
	// host as signed off instead of lost.
	Leaving bool `json:"leaving,omitempty"`
	// Update is the state of updates, nil when the host does not update from the overview.
	Update *update.Status `json:"update,omitempty"`
}

// SetSpeed sets the node's measured speed of one core.
func (m *Manager) SetSpeed(s capacity.Speed) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.speed = &s
}

// Speed is the node's measured speed of one core, nil while not measured.
func (m *Manager) Speed() *capacity.Speed {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.speed == nil {
		return nil
	}
	s := *m.speed
	return &s
}

// Busy counts the runners that run a job now.
func (m *Manager) Busy() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.classes {
		for _, r := range s.runners {
			if r.busy {
				n++
			}
		}
	}
	return n
}

// Status returns the current state of the host.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status()
}

// State returns the status and the decision log.
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return State{Status: m.status(), Time: m.now(), Events: append([]Event(nil), m.events...)}
}

func (m *Manager) status() Status {
	st := Status{Host: m.host.Name, Lifetime: m.host.Lifetime, Version: version.Get(), SchedulerVersion: version.Scheduler, Capacity: m.cap, Budget: m.budget, Skipped: m.skipped}
	if m.speed != nil {
		sp := *m.speed
		st.Speed = &sp
	}
	if m.CacheStats != nil {
		cs := m.CacheStats()
		st.ActionsCache = &cs
	}
	if m.ImageCacheStats != nil {
		is := m.ImageCacheStats()
		st.ImageCache = &is
	}
	if m.DiskStats != nil {
		ds := m.DiskStats()
		st.Disk = &ds
	}
	if m.external != nil {
		e := m.external.peak
		st.External = &e
	}
	active := m.overrides.Active(m.now())
	st.Overrides = active
	st.Accepting = m.host.Schedule.Open(m.now())
	if m.host.Schedule != nil {
		t := m.host.Schedule.Next(m.now())
		st.Until = &t
	}
	for _, n := range m.order {
		s := m.classes[n]
		m.expire(s)
		pc, ids := override.Apply(s.cfg.PlanClass(), override.RepoOf(s.cfg.Repo), m.host.Name, active)
		cs := ClassStatus{Name: n, Repo: override.RepoOf(s.cfg.Repo), Weight: s.cfg.Weight, MemoryMB: s.cfg.MemoryMB, Hardening: s.cfg.Runner.HardeningSummary(), Docker: s.cfg.Runner.DockerSummary(), Priority: pc.Priority,
			Exclusive: pc.Exclusive, Paused: pc.Paused, Overrides: ids, Assigned: s.assigned, Runners: len(s.runners), Waiting: s.waiting(),
			Available: s.available, Expected: s.expected, Coordinated: m.Coordinated[n], Warm: s.cfg.Warm, ActionsCache: s.cfg.ActionsCache && st.ActionsCache != nil && st.ActionsCache.Error == ""}
		if s.offline != nil {
			o := *s.offline
			cs.Offline = &o
		}
		if pc.Priority != s.cfg.Priority {
			p := s.cfg.Priority
			cs.ConfiguredPriority = &p
		}
		leaving := 0
		for n, r := range s.runners {
			rs := RunnerStatus{Name: n, Started: r.started, Busy: r.busy, Job: r.job, Usage: r.usage}
			if r.busy {
				cs.Busy++
			}
			if r.leaving {
				leaving++
			}
			if !r.busySince.IsZero() {
				t := r.busySince
				rs.BusySince = &t
			}
			cs.RunnerList = append(cs.RunnerList, rs)
		}
		cs.Idle = max(0, len(s.runners)-leaving-s.assigned)
		sort.Slice(cs.RunnerList, func(i, j int) bool { return cs.RunnerList[i].Started.Before(cs.RunnerList[j].Started) })
		if s.hold != nil {
			h := *s.hold
			cs.Hold = &h
		}
		if s.failures > 0 {
			cs.Failures = s.failures
			t := s.retryAt
			cs.RetryAt = &t
		}
		if !s.waitingSince.IsZero() {
			t := s.waitingSince
			cs.WaitingSince = &t
		}
		if m.Jobs != nil {
			if sum, ok := m.Jobs.Summary(n); ok {
				sum.Suggestion = jobstats.Suggest(sum, jobstats.Configured{Weight: s.cfg.Weight, MemoryMB: s.cfg.MemoryMB,
					CPUs: s.cfg.Runner.CPUs, Burst: s.cfg.Runner.Burst})
				cs.JobStats = &sum
			}
		}
		st.Used.CPU += cs.Runners * cs.Weight
		st.Used.MemoryMB += cs.Runners * s.cfg.MemoryMB
		st.Classes = append(st.Classes, cs)
	}
	sort.SliceStable(st.Classes, func(i, j int) bool { return st.Classes[i].Priority < st.Classes[j].Priority })
	return st
}

// ServeHTTP answers GET /status (current state), GET /api/state (state plus decision log) and
// GET /healthz (200 while the scheduling loop runs). All are read-only.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	var body any
	switch r.URL.Path {
	case "/status":
		body = m.Status()
	case "/api/state":
		body = m.State()
	case "/healthz":
		if !m.Healthy() {
			http.Error(w, "the scheduling loop is stuck", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
		return
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func suffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Offered returns the classes this host offers, in configuration order.
func (m *Manager) Offered() []config.Class {
	out := make([]config.Class, 0, len(m.order))
	for _, n := range m.order {
		out = append(out, m.classes[n].cfg)
	}
	return out
}

// MaxRunners is the most runners of a class the host could ever run at once (budget or class max).
func (m *Manager) MaxRunners(c config.Class) int { return m.maxRunners(c) }

func (m *Manager) maxRunners(c config.Class) int {
	n := min(m.full.CPU/c.Weight, m.full.MemoryMB/max(1, c.MemoryMB))
	if c.Max > 0 {
		n = min(n, c.Max)
	}
	return max(1, n)
}
