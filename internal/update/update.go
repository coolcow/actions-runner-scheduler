// Package update brings a scheduler to the version of the overview page (docs/updates.md):
// the overview names its build in the answer to every report, and a host updates when someone
// asks for it on the page or, with `update.auto`, by itself. It pulls the published image of
// that version and recreates its container in a helper container, because recreating its own
// container ends the process that started it; running runner containers are left alone, and
// the new scheduler adopts them.
//
// Three things keep an update from breaking a host: the target must be a commit of the source
// repository that is ahead of the running one (GitHub.Check), the image must say that it was
// built from that commit (Helper.Run), and a new scheduler that does not stay up is replaced
// by the previous image again. The helper container stays as the record of the update, so the
// scheduler that runs afterwards, new or old, knows how it ended (Updater.Resume).
package update

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Order is the overview's answer to a report.
type Order struct {
	// Version is the overview's build, a commit or tag: the target of an update.
	Version string `json:"version"`
	// SchedulerVersion is the last commit in that build that changed the scheduler itself.
	SchedulerVersion string `json:"schedulerVersion,omitempty"`
	// Request is set while someone asked on the page that this host updates; the host echoes
	// it in Status.Request once it took it.
	Request string `json:"request,omitempty"`
	// Auto asks the host to follow by itself even without update.auto in its own
	// configuration: the overview updates every node it updates itself (view.json update.nodes).
	Auto bool `json:"auto,omitempty"`
}

// States of an update.
const (
	Running = "running" // the helper container works
	Failed  = "failed"  // the last update did not happen; Message says why
	Current = "current" // nothing to do, the host already runs the target
)

// Status is what a host reports about updates.
type Status struct {
	// Auto: the host follows the overview's version by itself.
	Auto    bool       `json:"auto,omitempty"`
	State   string     `json:"state,omitempty"`
	Target  string     `json:"target,omitempty"`
	Message string     `json:"message,omitempty"`
	Time    *time.Time `json:"time,omitempty"`
	// Request is the last request from the page the host took.
	Request string `json:"request,omitempty"`
	// Compared says whether the overview's build is ahead of this host's, as the source
	// repository has it; absent while the host has not compared (yet) or runs the same scheduler.
	// The page offers an update only to a host that is behind.
	Compared *Comparison `json:"compared,omitempty"`
}

// Comparison is the host's build compared with the overview's.
type Comparison struct {
	// Version is the overview's build the host compared with.
	Version string `json:"version"`
	// Newer: that build is ahead of the host's; false when it is older or on another branch.
	Newer bool `json:"newer"`
}

// Updater decides on orders and runs at most one update at a time.
type Updater struct {
	Auto bool
	// Current and CurrentScheduler are this build's version.Get() and version.Scheduler.
	Current, CurrentScheduler string
	// Check resolves target to a full commit and makes sure it is ahead of the running build
	// from; it returns "" when the host already runs it.
	Check func(ctx context.Context, from, target string) (sha string, err error)
	// Newer, when set, says whether target is ahead of from, so that the page offers an
	// update only when it brings the host forward (Status.Compared).
	Newer func(ctx context.Context, from, target string) (bool, error)
	// Apply runs the update and returns when the helper is done. On success it usually does
	// not return, because the new container replaces this process.
	Apply func(ctx context.Context, j Job) error
	Log   *slog.Logger
	Now   func() time.Time

	mu sync.Mutex
	st Status
	// orderAuto is Order.Auto of the last order.
	orderAuto bool
	tried     map[string]bool
	// notYet holds versions an update found not ready (ErrNotYet), with when auto may try again.
	notYet map[string]time.Time
	wg     sync.WaitGroup
	// cmp is the last comparison with the overview's build cmpTarget, cmpFailed when the last
	// try for it failed, and comparing says that one is under way.
	cmp       *Comparison
	cmpTarget string
	cmpFailed time.Time
	comparing bool
}

// ErrNotYet says that the target is not ready to install yet (a release whose files are still
// being attached): auto tries it again after notYetAgain, not only after a restart.
var ErrNotYet = errors.New("not ready yet")

// notYetAgain is how long auto waits after ErrNotYet.
const notYetAgain = 10 * time.Minute

// compareAgain is how long a failed comparison waits before the next try.
const compareAgain = 10 * time.Minute

// Job is one update to apply.
type Job struct {
	// Version is the overview's build, the tag of the image; Commit the full commit GitHub
	// resolved it to, which the image must be built from.
	Version, Commit string
	// Request is the last request from the page this host took, "" when there was none.
	Request string
}

// Record is what the last update left on the host (the helper container, or a Windows node's
// update.json), read when a scheduler starts.
type Record struct {
	// Target is the version the update went to; Request the request from the page it answered.
	Target, Request string
	// Running: the helper still watches the new scheduler. Otherwise Failed says how it ended,
	// Message what the helper said last and Time when.
	Running bool
	Failed  bool
	Message string
	Time    time.Time
}

// Resume takes over what the last update left behind. The scheduler that starts after an update
// is either the new one, while the helper still watches it, or the old one again, after the
// helper went back: both report how the update ended, and the old one does not try the same
// version by itself again.
func (u *Updater) Resume(r Record) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.tried == nil {
		u.tried = map[string]bool{}
	}
	u.tried[r.Target] = true
	st := Status{Target: r.Target, Request: r.Request}
	switch {
	case r.Running:
		now := u.now()
		st.State, st.Time = Running, &now
	case r.Failed:
		st.State, st.Message, st.Time = Failed, r.Message, &r.Time
		u.Log.Warn("the last update failed", "target", r.Target, "error", r.Message)
	default:
		st.State, st.Message, st.Time = Current, "updated to "+r.Target, &r.Time
	}
	u.st = st
}

// Status returns the state of the last update.
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.st
	st.Auto = u.Auto || u.orderAuto
	if u.cmp != nil {
		c := *u.cmp
		st.Compared = &c
	}
	return st
}

var (
	ref = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._/-]{0,99}$`)
	// request is what the overview uses to name a request from the page. Anything else is not
	// taken: the name ends up as a label of the helper container.
	request = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)
)

// ValidRef says whether a version names a commit or tag an update can go to ("dev" and builds
// with local changes cannot).
func ValidRef(v string) bool {
	return ref.MatchString(v) && v != "dev" && !strings.Contains(v, "..")
}

// Handle acts on one order: a new request from the page, or with Auto a scheduler on the
// overview that differs from this one. It returns at once; the update runs in the background.
func (u *Updater) Handle(ctx context.Context, o Order) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.tried == nil {
		u.tried = map[string]bool{}
	}
	u.orderAuto = o.Auto
	manual := request.MatchString(o.Request) && o.Request != u.st.Request
	if manual {
		u.st.Request = o.Request
	}
	differs := cmp.Or(o.SchedulerVersion, o.Version) != cmp.Or(u.CurrentScheduler, u.Current)
	if differs {
		u.compare(ctx, o.Version)
	}
	if u.st.State == Running {
		return
	}
	// With auto, a host waits for the comparison and does not even try to go back to an older
	// overview; Check would refuse that anyway, but as a failed update.
	older := u.cmp != nil && u.cmp.Version == o.Version && !u.cmp.Newer
	pending := u.comparing && u.cmpTarget == o.Version
	waiting := u.now().Before(u.notYet[o.Version])
	auto := (u.Auto || o.Auto) && differs && !u.tried[o.Version] && !older && !pending && !waiting
	if !manual && !auto {
		return
	}
	now := u.now()
	if !ValidRef(o.Version) {
		u.st = Status{State: Failed, Target: o.Version, Message: "the overview's build " + o.Version + " names no commit", Time: &now, Request: u.st.Request}
		return
	}
	u.tried[o.Version] = true
	u.st = Status{State: Running, Target: o.Version, Time: &now, Request: u.st.Request}
	u.Log.Info("update started", "target", o.Version, "requested", manual)
	taken := u.st.Request
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		state, msg, err := u.run(ctx, o, taken)
		u.mu.Lock()
		defer u.mu.Unlock()
		end := u.now()
		if errors.Is(err, ErrNotYet) {
			// The release is not complete yet: auto tries this version again later.
			delete(u.tried, o.Version)
			if u.notYet == nil {
				u.notYet = map[string]time.Time{}
			}
			u.notYet[o.Version] = end.Add(notYetAgain)
		}
		u.st.State, u.st.Message, u.st.Time = state, msg, &end
		if state == Failed {
			u.Log.Warn("update failed", "target", o.Version, "error", msg)
		} else {
			u.Log.Info("update done", "target", o.Version, "result", msg)
		}
	}()
}

// compare finds out in the background whether target is ahead of this build, once per target,
// and again a while after it failed. The caller holds u.mu.
func (u *Updater) compare(ctx context.Context, target string) {
	from := u.from()
	if u.Newer == nil || from == "" || !ValidRef(target) || u.comparing {
		return
	}
	if u.cmpTarget == target && (u.cmp != nil || u.now().Sub(u.cmpFailed) < compareAgain) {
		return
	}
	if u.cmpTarget != target {
		u.cmp, u.cmpTarget, u.cmpFailed = nil, target, time.Time{}
	}
	u.comparing = true
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		newer, err := u.Newer(ctx, from, target)
		u.mu.Lock()
		defer u.mu.Unlock()
		u.comparing = false
		if u.cmpTarget != target {
			return // the overview moved on meanwhile
		}
		if err != nil {
			u.cmpFailed = u.now()
			u.Log.Warn("comparison with the overview's build failed", "target", target, "error", err)
			return
		}
		u.cmp = &Comparison{Version: target, Newer: newer}
	}()
}

// from is the running build to compare with, "" for a local build.
func (u *Updater) from() string {
	if !ValidRef(u.Current) || strings.Contains(u.Current, "+") {
		return ""
	}
	return u.Current
}

func (u *Updater) run(ctx context.Context, o Order, request string) (state, msg string, err error) {
	from := u.from() // "" for a local build: nothing to compare with
	sha, err := u.Check(ctx, from, o.Version)
	if err != nil {
		return Failed, err.Error(), err
	}
	if sha == "" {
		return Current, "already on " + o.Version, nil
	}
	err = u.Apply(ctx, Job{Version: o.Version, Commit: sha, Request: request})
	switch {
	case errors.Is(err, ErrHandedOver):
		// A Windows node: its helper finishes the update after this process ended.
		return Running, err.Error(), nil
	case err != nil:
		return Failed, err.Error(), err
	}
	// The helper ended well and this process is still here: Compose saw nothing to recreate.
	return Current, "updated to " + o.Version + "; the container was already up to date", nil
}

// Wait waits for a running update (tests).
func (u *Updater) Wait() { u.wg.Wait() }

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}
