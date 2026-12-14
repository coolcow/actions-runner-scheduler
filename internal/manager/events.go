package manager

import (
	"time"

	"github.com/actions/scaleset"
)

// Job is what GitHub tells about the job a runner took.
type Job struct {
	Repo     string    `json:"repo"`
	Name     string    `json:"name"`
	RunID    int64     `json:"runId,omitempty"`
	Event    string    `json:"event,omitempty"`
	QueuedAt time.Time `json:"queuedAt,omitzero"`
}

func jobOf(b scaleset.JobMessageBase) Job {
	repo := b.RepositoryName
	if b.OwnerName != "" {
		repo = b.OwnerName + "/" + b.RepositoryName
	}
	return Job{Repo: repo, Name: b.JobDisplayName, RunID: b.WorkflowRunID, Event: b.EventName, QueuedAt: b.QueueTime}
}

// Event kinds in the decision log.
const (
	EventStart = "start" // the planner started runners for waiting jobs; Reason "warm": ahead of jobs
	// EventRetire: idle runners leave, because a waiting job, an exclusive class or a smaller
	// budget needs their room: Reason is plan.Retire*, Blocker the class that needs it.
	EventRetire    = "retire"
	EventHold      = "hold"      // a class with waiting jobs starts nothing, Reason says why
	EventBackoff   = "backoff"   // a runner did not start or exited before it took a job; the class pauses
	EventJobStart  = "job-start" // a runner took a job
	EventJobFinish = "job-finish"
	// EventJobGone: a job left before a runner had it. It was cancelled while it waited, or
	// GitHub took it back to assign it anew (Manager.JobCompleted).
	EventJobGone = "job-gone"
	// EventOverride: a priority override began (Result "on") or ended ("off") for the class;
	// Reason holds the override ID.
	EventOverride = "override"
	// EventOOM: the kernel killed processes of a runner because it ran out of memory (Count of
	// them), seen at the runner's next measurement (ObserveUsage); Job is the job it ran.
	EventOOM = "oom"
)

// ReasonBackoff: the class pauses after runners did not start or exited without a job (broken
// image or command).
const ReasonBackoff = "backoff"

// Reasons of an EventBackoff.
const (
	// BackoffStart: the runner could not be registered or its container did not start.
	BackoffStart = "start"
	// BackoffExit: the runner's container exited before it took a job.
	BackoffExit = "exit"
)

// Event is one entry of the decision log: what the manager did or did not do, and why.
type Event struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Class   string    `json:"class"`
	Count   int       `json:"count,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	Blocker string    `json:"blocker,omitempty"`
	Runner  string    `json:"runner,omitempty"`
	Job     *Job      `json:"job,omitempty"`
	Result  string    `json:"result,omitempty"`
}

// maxEvents bounds the decision log kept in memory.
const maxEvents = 500

// record appends an event; the caller holds m.mu.
func (m *Manager) record(e Event) {
	e.Time = m.now()
	m.events = append(m.events, e)
	if over := len(m.events) - maxEvents; over > 0 {
		m.events = append(m.events[:0:0], m.events[over:]...)
	}
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

// Changed receives a value after every new event in the decision log (several in a row may come
// as one), so the reporter can tell the overview at once.
func (m *Manager) Changed() <-chan struct{} { return m.changed }
