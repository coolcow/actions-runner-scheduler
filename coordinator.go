package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/dispatch"
	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
	"github.com/coolcow/actions-runner-scheduler/internal/manager"
)

// coordinatorName is the machine name the coordinator signs its sessions with.
const coordinatorName = "coordinator"

// coordGitHub is the coordinator's side of GitHub (dispatch.GitHub): one scale set per
// class, named like the class, signed in as the GitHub App whose key the coordinator holds.
type coordGitHub struct {
	app     *ghapp.App
	log     *slog.Logger
	mu      sync.Mutex
	classes map[string]*github // by dispatch.Class.Key
	// connect replaces the client of a repository (tests).
	connect func(repo string) (scaleSets, error)
}

// of is the GitHub side of one class: a host of its own with only that class, so that its runner
// group and its scale set's name are the class's.
func (c *coordGitHub) of(cl dispatch.Class) (*github, config.Class) {
	cc := config.Class{Name: cl.Name, Repo: cl.Repo, Labels: cl.Labels}
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.classes[cl.Key()]; ok {
		return g, cc
	}
	host := &config.Host{Name: coordinatorName, RunnerGroup: cl.RunnerGroup, Classes: []config.Class{cc}}
	g := newGitHub(host, &signIn{app: c.app})
	g.scaleSetName = func(cc config.Class) string { return cc.Name }
	if c.connect != nil {
		g.connect = c.connect
	}
	if c.classes == nil {
		c.classes = map[string]*github{}
	}
	c.classes[cl.Key()] = g
	return g, cc
}

func (c *coordGitHub) Listen(ctx context.Context, cl dispatch.Class, l dispatch.Listener) {
	g, cc := c.of(cl)
	log := c.log.With("class", cl.Name, "repo", cl.Repo)
	g.listen(ctx, coordTarget{l: l, log: log}, cc, log)
}

func (c *coordGitHub) JIT(ctx context.Context, cl dispatch.Class, runner string) (string, error) {
	g, _ := c.of(cl)
	return g.jit(ctx, cl.Name, runner)
}

func (c *coordGitHub) Release(ctx context.Context, cl dispatch.Class, runner string) (bool, error) {
	g, _ := c.of(cl)
	return g.release(ctx, cl.Name, runner)
}

// coordTarget lets the coordinator take the messages of a class's scale set.
type coordTarget struct {
	l   dispatch.Listener
	log *slog.Logger
}

func (t coordTarget) JobCapacity(string) int            { return t.l.Capacity() }
func (t coordTarget) Connected(string)                  { t.l.Connected() }
func (t coordTarget) Disconnected(_ string, why string) { t.l.Disconnected(why) }
func (t coordTarget) Scaler(_ string, a manager.Acquirer) listener.Scaler {
	return &coordScaler{l: t.l, acquirer: a, log: t.log}
}

// coordScaler acquires every job GitHub offers the scale set (GitHub offers no more than the
// capacity the coordinator reports) and tells the coordinator what happened.
type coordScaler struct {
	l        dispatch.Listener
	acquirer manager.Acquirer
	log      *slog.Logger
}

func jobOf(b scaleset.JobMessageBase) dispatch.Job {
	repo := b.RepositoryName
	if b.OwnerName != "" {
		repo = b.OwnerName + "/" + b.RepositoryName
	}
	return dispatch.Job{Request: b.RunnerRequestID, Repo: repo, Name: b.JobDisplayName, RunID: b.WorkflowRunID,
		Event: b.EventName, QueuedAt: b.QueueTime}
}

func (s *coordScaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	if msg == nil {
		return nil
	}
	if len(msg.JobAvailableMessages) > 0 {
		ids := make([]int64, 0, len(msg.JobAvailableMessages))
		offered := map[int64]dispatch.Job{}
		for _, j := range msg.JobAvailableMessages {
			ids = append(ids, j.RunnerRequestID)
			offered[j.RunnerRequestID] = jobOf(j.JobMessageBase)
		}
		got, err := s.acquirer.AcquireJobs(ctx, ids)
		if err != nil {
			return fmt.Errorf("acquire jobs: %w", err)
		}
		if s.log != nil {
			s.log.Info("jobs offered by GitHub", "offered", ids, "acquired", got)
		}
		jobs := make([]dispatch.Job, 0, len(got))
		for _, id := range got {
			if j, ok := offered[id]; ok {
				jobs = append(jobs, j)
			}
		}
		if len(jobs) > 0 {
			s.l.Acquired(jobs)
		}
	}
	if len(msg.JobStartedMessages) > 0 {
		jobs := make([]dispatch.Job, 0, len(msg.JobStartedMessages))
		for _, j := range msg.JobStartedMessages {
			d := jobOf(j.JobMessageBase)
			d.Runner = j.RunnerName
			jobs = append(jobs, d)
		}
		s.l.Started(jobs)
	}
	if len(msg.JobCompletedMessages) > 0 {
		jobs := make([]dispatch.Job, 0, len(msg.JobCompletedMessages))
		for _, j := range msg.JobCompletedMessages {
			d := jobOf(j.JobMessageBase)
			d.Runner, d.Result = j.RunnerName, j.Result
			jobs = append(jobs, d)
		}
		s.l.Ended(jobs)
	}
	if msg.Statistics != nil {
		st := msg.Statistics
		if s.log != nil && (msg.MessageID == listener.InitialMessageID || st.TotalAvailableJobs+st.TotalAssignedJobs > 0) {
			s.log.Info("statistics from GitHub", "available", st.TotalAvailableJobs, "assigned", st.TotalAssignedJobs,
				"running", st.TotalRunningJobs, "message", msg.MessageID)
		}
		s.l.Statistics(dispatch.Stats{Available: st.TotalAvailableJobs, Waiting: max(0, st.TotalAssignedJobs-st.TotalRunningJobs),
			Initial: msg.MessageID == listener.InitialMessageID})
	}
	return nil
}
