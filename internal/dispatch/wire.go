// Package dispatch is the coordinator of the coordinator: it holds one runner scale set per
// class for all coordinated machines, takes every job GitHub offers there and hands it to the
// machine that has room for it, the most urgent class first. The machines run the runners and
// keep their own budget; they learn of their jobs from the coordinator instead of from GitHub
// (docs/coordinator.md "One coordinator for all nodes").
//
// This file holds what the coordinator and the machines say to each other.
package dispatch

import (
	"time"
)

// Paths of the coordinator's job dispatch. A machine signs in with its report token.
const (
	// PollPath: the machine says how much room it has and waits up to PollWait for news.
	PollPath = "/api/host/dispatch"
	// RunnerPath: the machine asks for the one-time configuration of a runner it starts.
	RunnerPath = "/api/host/runner"
	// ReleasePath: the machine asks to take back the registration of an idle runner.
	ReleasePath = "/api/host/release"
)

// PollWait is how long the coordinator holds a poll without news. It stays below the write
// timeouts of the overview and the coordinator (one minute), which a poll passes through.
const PollWait = 20 * time.Second

// Poll is what a machine sends: everything it has seen up to Ack, and its classes now.
type Poll struct {
	// Ack is the sequence number of the last news the machine applied (0 at its start), of the
	// coordinator's Epoch.
	Ack   int64  `json:"ack"`
	Epoch string `json:"epoch,omitempty"`
	// Start is a number the machine picks at its start: a new one says that it forgot all news,
	// so the coordinator sends what is still open again.
	Start   string  `json:"start"`
	Classes []Offer `json:"classes"`
	// Leaving: the machine stops; its jobs that wait go to other machines.
	Leaving bool `json:"leaving,omitempty"`
	// Speed is the machine's measured speed of one core (capacity.Speed), 0 while not measured.
	// The coordinator prefers faster machines among those that would start a job at once.
	Speed float64 `json:"speed,omitempty"`
	// Versions are the versions of its configuration and overrides the machine has applied. When
	// one differs from the coordinator's, the poll is answered at once, so a machine catches up
	// right after a disruption; while they agree, a change wakes the poll.
	Versions *Versions `json:"versions,omitempty"`
}

// Versions name a state of a machine's configuration (the ETag at view.HostConfigPath) and of
// the overrides (the ETag at override.HostPath). Empty: not kept by the coordinator, or not
// read yet.
type Versions struct {
	Config    string `json:"config,omitempty"`
	Overrides string `json:"overrides,omitempty"`
}

// Behind says whether known lacks a change of v: a version that both sides have and that
// differs.
func (v Versions) Behind(known Versions) bool {
	return (v.Config != "" && known.Config != "" && v.Config != known.Config) ||
		(v.Overrides != "" && known.Overrides != "" && v.Overrides != known.Overrides)
}

// Offer is one class of a machine and the room it has for it now.
type Offer struct {
	Class
	// Priority is the class's priority on the machine now, with overrides.
	Priority int `json:"priority"`
	// Room is how many more jobs of the class the machine takes now: those it would start at once,
	// plus one to wait for room it keeps free (the reservation, manager.Manager.JobCapacity).
	Room int `json:"room"`
	// Start is the part of Room the machine would start at once.
	Start int `json:"start"`
	// Idle is the part of Start that idle runners of the class (warm runners) take the moment a
	// job comes, without a runner to start first.
	Idle int `json:"idle,omitempty"`
	// Stuck is how many of the class's jobs wait on the machine without a runner coming: the
	// planner holds them back.
	Stuck int `json:"stuck,omitempty"`
	// Busy names the runners of the class that have a job.
	Busy []string `json:"busy,omitempty"`
	// Preference is the machine's preference factor for the class (config.Preference), nil for
	// the default of 1. It multiplies the measured speed; 0 makes the machine a reserve.
	Preference *float64 `json:"preference,omitempty"`
}

// Class is what makes a class the same on every machine: its scale set.
type Class struct {
	Name string `json:"name"`
	// Repo is https://github.com/<owner>/<repo>.
	Repo        string   `json:"repo"`
	Labels      []string `json:"labels"`
	RunnerGroup string   `json:"runnerGroup"`
}

// Key names a class across machines.
func (c Class) Key() string { return c.Repo + "#" + c.Name }

// Answer is the coordinator's answer to a poll: the news the machine has not applied yet.
type Answer struct {
	// Epoch names the coordinator's run: the sequence numbers start anew when it restarts.
	Epoch string `json:"epoch"`
	News  []News `json:"news,omitempty"`
	// Classes says per class whether the coordinator reaches GitHub (missing: not known yet).
	Classes map[string]ClassState `json:"classes,omitempty"`
	// Versions are the coordinator's versions of the machine's configuration and of the
	// overrides: the machine reads what differs from its own at once. Missing from a coordinator
	// that does not tell them; the machine then reads them on its own every minute.
	Versions *Versions `json:"versions,omitempty"`
}

// ClassState is the coordinator's side of a class.
type ClassState struct {
	// Offline is a short reason while the class's scale set has no session with GitHub, or the
	// coordinator refuses the class.
	Offline string `json:"offline,omitempty"`
}

// News is one change for a machine, about one class.
type News struct {
	Seq   int64  `json:"seq"`
	Class string `json:"class"`
	// Queued are jobs the coordinator gave the machine.
	Queued []Job `json:"queued,omitempty"`
	// Started and Ended are jobs that started or ended on the machine's runners; an Ended job
	// without a runner left before it had one.
	Started []Job `json:"started,omitempty"`
	Ended   []Job `json:"ended,omitempty"`
	// Assigned and Available are the machine's share of the scale set (its jobs, waiting and
	// running) and the jobs no machine has yet: what GitHub's statistics say to a machine that
	// listens itself.
	Assigned  int `json:"assigned"`
	Available int `json:"available"`
}

// Job is one job of a class.
type Job struct {
	Request  int64     `json:"request"`
	Runner   string    `json:"runner,omitempty"`
	Repo     string    `json:"repo,omitempty"`
	Name     string    `json:"name,omitempty"`
	RunID    int64     `json:"runId,omitempty"`
	Event    string    `json:"event,omitempty"`
	QueuedAt time.Time `json:"queuedAt,omitzero"`
	Result   string    `json:"result,omitempty"`
}

// RunnerRequest asks for a runner's one-time configuration (RunnerPath) or to release it
// (ReleasePath).
type RunnerRequest struct {
	Class  string `json:"class"`
	Repo   string `json:"repo"`
	Runner string `json:"runner"`
}

// RunnerAnswer is the answer at RunnerPath: the runner's JIT configuration, a secret that goes to
// the runner's environment and nowhere else.
type RunnerAnswer struct {
	JIT string `json:"jit"`
}

// ReleaseAnswer is the answer at ReleasePath: busy says that the runner has a job and stays.
type ReleaseAnswer struct {
	Busy bool `json:"busy"`
}
