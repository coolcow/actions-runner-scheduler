package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/actions/scaleset"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/dispatch"
	"github.com/coolcow/arsch/internal/manager"
)

// coordinated is a machine's side of the coordinator (config.Host.Coordinated): it tells
// the coordinator its room, applies the jobs it hands out as GitHub's messages, and registers its
// runners through it. The machine needs no session with GitHub for these classes.
type coordinated struct {
	base    string // the overview, as in report.url without /api/report
	token   string
	host    *config.Host
	classes map[string]config.Class // the coordinated classes by name
	mgr     *manager.Manager
	client  *http.Client
	log     *slog.Logger
	start   string
	epoch   string
	ack     int64
	// failing: the last poll failed; logged once until the next success.
	failing bool
	// push hears of changes of the configuration and the overrides; nil: none.
	push *pushed
	// offered are the classes the last poll offered.
	offered []string
}

// safetyNet is how often a node reads its configuration and the overrides on its own while the
// coordinator tells it of every change: only in case a notice got lost.
const safetyNet = 10 * time.Minute

// pushed is how a coordinated node hears at once that its configuration or the overrides
// changed: every poll tells the coordinator the versions it applied, and every answer brings
// the coordinator's (dispatch.Versions). A disruption loses nothing: the first poll after it
// finds the difference. While the coordinator tells versions (on), the node reads both on its
// own only every safetyNet.
type pushed struct {
	on                atomic.Bool
	config, overrides chan struct{}
	// knownConfig and knownOverrides give the versions applied; nil or "": none to compare.
	knownConfig, knownOverrides func() string
}

func newPushed() *pushed {
	return &pushed{config: make(chan struct{}, 1), overrides: make(chan struct{}, 1)}
}

// every is interval, or safetyNet while the coordinator tells of changes.
func (p *pushed) every(interval time.Duration) func() time.Duration {
	return func() time.Duration {
		if p.on.Load() {
			return max(interval, safetyNet)
		}
		return interval
	}
}

func (p *pushed) known() dispatch.Versions {
	var v dispatch.Versions
	if p.knownConfig != nil {
		v.Config = p.knownConfig()
	}
	if p.knownOverrides != nil {
		v.Overrides = p.knownOverrides()
	}
	return v
}

// heard takes the versions of an answer and asks for a read of what changed.
func (p *pushed) heard(v *dispatch.Versions) {
	p.on.Store(v != nil)
	if v == nil {
		return
	}
	known := p.known()
	if v.Config != "" && known.Config != "" && v.Config != known.Config {
		nudge(p.config)
	}
	if v.Overrides != "" && known.Overrides != "" && v.Overrides != known.Overrides {
		nudge(p.overrides)
	}
}

func nudge(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// overviewBase is the overview's address of a report URL.
func overviewBase(reportURL string) (string, error) {
	u, err := url.Parse(reportURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("report url %q is no URL", reportURL)
	}
	u.Path = strings.TrimSuffix(u.Path, "/api/report")
	u.RawQuery, u.Fragment = "", ""
	return strings.TrimSuffix(u.String(), "/"), nil
}

func newCoordinated(host *config.Host, token string, log *slog.Logger) (*coordinated, error) {
	if token == "" {
		return nil, fmt.Errorf("coordinated: the machine signs in at the coordinator with its report token, and environment variable %s is empty", host.Report.TokenEnv)
	}
	base, err := overviewBase(host.Report.URL)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	c := &coordinated{base: base, token: token, host: host, classes: map[string]config.Class{}, log: log,
		client: &http.Client{Timeout: dispatch.PollWait + 30*time.Second}, start: hex.EncodeToString(b)}
	for _, cl := range host.Classes {
		if host.IsCoordinated(cl) {
			c.classes[cl.Name] = cl
		}
	}
	return c, nil
}

// names are the coordinated classes the manager offers.
func (c *coordinated) names() []string {
	var out []string
	for _, cl := range c.mgr.Offered() {
		if _, ok := c.classes[cl.Name]; ok {
			out = append(out, cl.Name)
		}
	}
	return out
}

func (c *coordinated) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.Unmarshal(raw, out)
}

// poll is one round: the room now, and the news since the last one.
func (c *coordinated) poll(ctx context.Context, leaving bool) (dispatch.Answer, error) {
	p := dispatch.Poll{Ack: c.ack, Epoch: c.epoch, Start: c.start, Leaving: leaving}
	if c.push != nil {
		v := c.push.known()
		p.Versions = &v
	}
	if sp := c.mgr.Speed(); sp != nil {
		p.Speed = sp.Score
	}
	for _, r := range c.mgr.Rooms(c.names()) {
		cl := c.classes[r.Class]
		p.Classes = append(p.Classes, dispatch.Offer{
			Class:    dispatch.Class{Name: cl.Name, Repo: cl.Repo, Labels: cl.Labels, RunnerGroup: c.host.RunnerGroup},
			Priority: r.Priority, Room: r.Start + r.Wait, Start: r.Start, Idle: r.Idle, Stuck: r.Stuck, Busy: r.Busy,
			Preference: c.host.PreferenceOf(cl.Name),
		})
	}
	c.offered = c.offered[:0]
	for _, o := range p.Classes {
		c.offered = append(c.offered, o.Name)
	}
	var a dispatch.Answer
	err := c.post(ctx, dispatch.PollPath, p, &a)
	return a, err
}

// run polls until ctx ends. signOff follows once the starts under way are done.
func (c *coordinated) run(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		a, err := c.poll(ctx, false)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			if !c.failing {
				c.log.Warn("the coordinator does not answer; no new jobs for the coordinated classes", "error", err)
			}
			c.failing = true
			for _, n := range c.names() {
				c.mgr.Disconnected(n, "the coordinator does not answer")
			}
			c.client.CloseIdleConnections()
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			wait = min(2*wait, 30*time.Second)
			continue
		}
		if c.failing {
			c.log.Info("the coordinator answers again")
		}
		c.failing, wait = false, time.Second
		if c.push != nil {
			c.push.heard(a.Versions)
		}
		c.apply(ctx, a)
	}
}

// signOff tells the coordinator that the node leaves, so it hands the waiting jobs on at once.
// It comes after the starts under way are done (manager.Run returned): the coordinator registers
// no runner of a node that left, and such a start would fail and make its class back off.
func (c *coordinated) signOff(ctx context.Context) {
	bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := c.poll(bye, true); err != nil {
		c.log.Warn("sign-off at the coordinator failed", "error", err)
	}
}

// apply hands the news to the manager in the order they came, as the messages of a scale set.
func (c *coordinated) apply(ctx context.Context, a dispatch.Answer) {
	if a.Epoch != c.epoch {
		// The coordinator started anew: its numbers do too.
		c.epoch, c.ack = a.Epoch, 0
	}
	// A class offered but not in the answer is one the coordinator neither takes nor refuses
	// yet: this node's configuration is behind, and the node starts anew with the new one in a
	// moment. Until then it is not taken; without a reason it raises no attention.
	for _, name := range c.offered {
		if _, ok := a.Classes[name]; !ok && a.Versions != nil {
			c.mgr.Disconnected(name, "")
		}
	}
	for name, st := range a.Classes {
		if _, ok := c.classes[name]; !ok {
			continue
		}
		if st.Offline != "" {
			c.mgr.Disconnected(name, st.Offline)
		} else {
			c.mgr.Connected(name)
		}
	}
	news := slices.Clone(a.News)
	slices.SortFunc(news, func(x, y dispatch.News) int { return int(x.Seq - y.Seq) })
	for _, n := range news {
		if n.Seq <= c.ack {
			continue
		}
		c.ack = n.Seq
		if _, ok := c.classes[n.Class]; !ok {
			continue
		}
		log := c.log.With("class", n.Class)
		var queued []manager.JobQueued
		for _, j := range n.Queued {
			log.Info("job from the coordinator", "job", j.Name, "run", j.RunID, "request", j.Request)
			queued = append(queued, manager.JobQueued{Request: j.Request, QueuedAt: j.QueuedAt})
		}
		if len(queued) > 0 {
			c.mgr.Queued(n.Class, queued)
		}
		var started []manager.JobStart
		for _, j := range n.Started {
			log.Info("job started", "job", j.Name, "run", j.RunID, "runner", j.Runner)
			started = append(started, manager.JobStart{Runner: j.Runner, Job: managerJob(j), Request: j.Request})
		}
		var ended []manager.JobEnd
		for _, j := range n.Ended {
			log.Info("job completed", "job", j.Name, "run", j.RunID, "runner", j.Runner, "result", j.Result)
			ended = append(ended, manager.JobEnd{Runner: j.Runner, Job: managerJob(j), Result: j.Result, Request: j.Request})
		}
		c.mgr.Message(ctx, n.Class, started, ended,
			&scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: n.Assigned, TotalAvailableJobs: n.Available})
	}
}

func managerJob(j dispatch.Job) manager.Job {
	return manager.Job{Repo: j.Repo, Name: j.Name, RunID: j.RunID, Event: j.Event, QueuedAt: j.QueuedAt}
}

// jit fetches a runner's one-time configuration from the coordinator (manager.JIT).
func (c *coordinated) jit(ctx context.Context, class, runner string) (string, error) {
	cl := c.classes[class]
	var a dispatch.RunnerAnswer
	if err := c.post(ctx, dispatch.RunnerPath, dispatch.RunnerRequest{Class: class, Repo: cl.Repo, Runner: runner}, &a); err != nil {
		return "", err
	}
	if a.JIT == "" {
		return "", errors.New("the coordinator sent no runner configuration")
	}
	return a.JIT, nil
}

// release asks the coordinator to take a runner's registration back (manager.Release).
func (c *coordinated) release(ctx context.Context, class, runner string) (bool, error) {
	cl := c.classes[class]
	var a dispatch.ReleaseAnswer
	err := c.post(ctx, dispatch.ReleasePath, dispatch.RunnerRequest{Class: class, Repo: cl.Repo, Runner: runner}, &a)
	return a.Busy, err
}
