package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
	"github.com/coolcow/actions-runner-scheduler/internal/manager"
	"github.com/coolcow/actions-runner-scheduler/internal/version"
)

// scaleSets is the part of GitHub's runner scale set API the scheduler uses (*scaleset.Client in
// production, a fake in the tests).
type scaleSets interface {
	GetRunnerGroupByName(ctx context.Context, runnerGroup string) (*scaleset.RunnerGroup, error)
	GetRunnerScaleSet(ctx context.Context, runnerGroupID int, runnerScaleSetName string) (*scaleset.RunnerScaleSet, error)
	ListRunnerScaleSets(ctx context.Context, runnerGroupID int) ([]scaleset.RunnerScaleSet, error)
	CreateRunnerScaleSet(ctx context.Context, runnerScaleSet *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error)
	UpdateRunnerScaleSet(ctx context.Context, runnerScaleSetID int, runnerScaleSet *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error)
	DeleteRunnerScaleSet(ctx context.Context, runnerScaleSetID int) error
	GenerateJitRunnerConfig(ctx context.Context, jitRunnerSetting *scaleset.RunnerScaleSetJitRunnerSetting, scaleSetID int) (*scaleset.RunnerScaleSetJitRunnerConfig, error)
	GetRunnerByName(ctx context.Context, runnerName string) (*scaleset.RunnerReference, error)
	RemoveRunner(ctx context.Context, runnerID int64) error
	MessageSessionClient(ctx context.Context, runnerScaleSetID int, owner string, options ...scaleset.HTTPOption) (*scaleset.MessageSessionClient, error)
}

// github is the scheduler's side of GitHub: one client per repository, one scale set per class.
type github struct {
	token string
	host  *config.Host
	// connect creates the client of a repository (https://github.com/<owner>/<repo>).
	connect func(repo string) (scaleSets, error)
	// http carries every request to GitHub; resumed drops its idle connections.
	http     *http.Client
	mu       sync.Mutex
	clients  map[string]scaleSets               // per repo
	ids      map[string]int                     // class -> scale set id
	sessions map[string]context.CancelCauseFunc // class -> end of its listener's session
	// scaleSetName names the scale set of a class (default: host.ScaleSetName, one per machine).
	scaleSetName func(config.Class) string
	// visible keeps classes of public repositories out unless they allow it (visibility.go).
	visible *visibility
}

// sessionTarget is who a listener works for: the machine's manager, or the coordinator.
type sessionTarget interface {
	// JobCapacity is how many jobs of the class the scale set takes now.
	JobCapacity(class string) int
	Connected(class string)
	Disconnected(class, reason string)
	// Scaler handles the class's messages; it acquires the jobs it wants through a.
	Scaler(class string, a manager.Acquirer) listener.Scaler
}

// managerTarget lets a machine's manager take the messages of its own scale sets.
type managerTarget struct{ *manager.Manager }

func (t managerTarget) Scaler(class string, a manager.Acquirer) listener.Scaler {
	return &manager.ClassScaler{Manager: t.Manager, Class: class, Acquirer: a}
}

// newGitHub signs in the way of s: as the GitHub App with its key here, with the overview's
// tokens, or with the personal access token.
func newGitHub(host *config.Host, s *signIn) *github {
	token, app := s.token, s.app
	g := &github{token: token, host: host, http: scaleset.NewHTTPClient(scaleset.HTTPClientConfig{}),
		clients: map[string]scaleSets{}, ids: map[string]int{}, sessions: map[string]context.CancelCauseFunc{},
		scaleSetName: host.ScaleSetName}
	g.visible = newVisibility(visibilityClient())
	retry := scaleset.DefaultRetryConfig()
	retry.MaxElapsed = requestBudget
	info := scaleset.SystemInfo{System: "actions-runner-scheduler", Subsystem: "scheduler", Version: version.Get()}
	if s.broker != nil {
		// The overview's tokens are for the repositories of this host's classes, and may
		// register runners there and nothing else.
		base := g.http.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		g.http.Transport = &freshToken{base: base, tokens: s.broker.For(ghapp.PurposeRunners, classRepos(host)...)}
		g.token = brokered
	}
	g.connect = func(repo string) (scaleSets, error) {
		if app != nil {
			ctx, cancel := context.WithTimeout(context.Background(), requestBudget)
			defer cancel()
			// The installation of this repository's owner: the coordinator's App has no Repo
			// of its own, and a machine's classes may belong to several owners.
			id, err := app.InstallationFor(ctx, repo)
			if err != nil {
				return nil, err
			}
			return scaleset.NewClientWithGitHubApp(scaleset.ClientWithGitHubAppConfig{
				GitHubConfigURL: repo,
				GitHubAppAuth:   scaleset.GitHubAppAuth{ClientID: app.ClientID, InstallationID: id, PrivateKey: app.PEM},
				SystemInfo:      info,
			}, scaleset.WithHTTPClient(g.http), scaleset.WithRetry(retry))
		}
		return scaleset.NewClientWithPersonalAccessToken(scaleset.NewClientWithPersonalAccessTokenConfig{
			GitHubConfigURL:     repo,
			PersonalAccessToken: g.token,
			SystemInfo:          info,
		}, scaleset.WithHTTPClient(g.http), scaleset.WithRetry(retry))
	}
	return g
}

func (g *github) client(repo string) (scaleSets, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.clients[repo]; ok {
		return c, nil
	}
	c, err := g.connect(repo)
	if err != nil {
		return nil, err
	}
	g.clients[repo] = c
	return c, nil
}

// classClient returns the client of the class's repository.
func (g *github) classClient(class string) (scaleSets, error) {
	for _, c := range g.host.Classes {
		if c.Name == class {
			return g.client(c.Repo)
		}
	}
	return nil, fmt.Errorf("unknown class %s", class)
}

// jit registers a runner in the class's scale set and returns its one-time configuration
// (manager.JIT).
func (g *github) jit(ctx context.Context, class, runnerName string) (string, error) {
	// Checked again for every runner: a repository made public while its class runs gets no
	// new runner once the last answer is older than visibilityTTL.
	for _, c := range g.host.Classes {
		if c.Name == class {
			if err := g.visible.allowed(ctx, c.Name, c.Repo, c.AllowPublicRepository); err != nil {
				return "", err
			}
		}
	}
	client, err := g.classClient(class)
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	id := g.ids[class]
	g.mu.Unlock()
	if id == 0 {
		return "", fmt.Errorf("scale set of %s not registered yet", class)
	}
	cfg, err := client.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: runnerName}, id)
	if err != nil {
		return "", err
	}
	return cfg.EncodedJITConfig, nil
}

// release takes a runner's registration back (manager.Release). GitHub refuses while the runner
// has a job, which is the one reliable way to learn that: busy is true then. A runner GitHub no
// longer knows has no job either.
func (g *github) release(ctx context.Context, class, runnerName string) (busy bool, err error) {
	client, err := g.classClient(class)
	if err != nil {
		return false, err
	}
	ref, err := client.GetRunnerByName(ctx, runnerName)
	if err != nil {
		return false, fmt.Errorf("look up runner %s: %w", runnerName, err)
	}
	if ref == nil {
		return false, nil
	}
	switch err := client.RemoveRunner(ctx, int64(ref.ID)); {
	case err == nil, errors.Is(err, scaleset.RunnerNotFoundError):
		return false, nil
	case errors.Is(err, scaleset.JobStillRunningError):
		return true, nil
	default:
		return false, fmt.Errorf("remove runner %s: %w", runnerName, err)
	}
}

// groupID is the ID of the host's runner group in the client's repository.
func (g *github) groupID(ctx context.Context, client scaleSets) (int, error) {
	if g.host.RunnerGroup == scaleset.DefaultRunnerGroup {
		return 1, nil
	}
	group, err := client.GetRunnerGroupByName(ctx, g.host.RunnerGroup)
	if err != nil {
		return 0, err
	}
	return group.ID, nil
}

// ensureScaleSet creates the class's scale set or updates its labels; it is never deleted on
// shutdown, so jobs queued for it wait for the next start instead of failing.
func (g *github) ensureScaleSet(ctx context.Context, client scaleSets, cl config.Class) (int, error) {
	groupID, err := g.groupID(ctx, client)
	if err != nil {
		return 0, err
	}
	labels := make([]scaleset.Label, 0, len(cl.Labels))
	for _, l := range cl.Labels {
		labels = append(labels, scaleset.Label{Name: l})
	}
	want := &scaleset.RunnerScaleSet{
		Name: g.scaleSetName(cl), RunnerGroupID: groupID, Labels: labels,
		RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
	}
	existing, err := client.GetRunnerScaleSet(ctx, groupID, want.Name)
	if err != nil {
		return 0, err
	}
	var set *scaleset.RunnerScaleSet
	if existing == nil {
		set, err = client.CreateRunnerScaleSet(ctx, want)
	} else {
		set, err = client.UpdateRunnerScaleSet(ctx, existing.ID, want)
	}
	if err != nil {
		return 0, err
	}
	g.mu.Lock()
	g.ids[cl.Name] = set.ID
	g.mu.Unlock()
	return set.ID, nil
}

// listen keeps the class's listener running; GitHub drops sessions now and then, so every
// failure is retried after a pause until the manager stops. The session stays open outside the
// host's schedule too: the host then reports no room for new jobs (Manager.JobCapacity), so
// GitHub gives them to other hosts, while the messages about its own jobs keep arriving.
func (g *github) listen(ctx context.Context, mgr sessionTarget, cl config.Class, log *slog.Logger) {
	hostname, _ := os.Hostname()
	for ctx.Err() == nil {
		err := func() error {
			if err := g.visible.allowed(ctx, cl.Name, cl.Repo, cl.AllowPublicRepository); err != nil {
				return err
			}
			client, err := g.client(cl.Repo)
			if err != nil {
				return err
			}
			id, err := g.ensureScaleSet(ctx, client, cl)
			if err != nil {
				return fmt.Errorf("scale set: %w", err)
			}
			session, err := client.MessageSessionClient(ctx, id, g.host.Name+"-"+hostname)
			if err != nil {
				return fmt.Errorf("session: %w", err)
			}
			defer func() {
				// Bounded: a GitHub that does not answer must not hold up the shutdown.
				cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = session.Close(cctx)
			}()
			// The scale set's capacity tells GitHub how many jobs this host can hold now: it
			// follows the shared budget, so a job this host could not start goes to another host
			// with the same class instead of waiting here.
			l, err := listener.New(session, listener.Config{ScaleSetID: id, MaxRunners: mgr.JobCapacity(cl.Name), Logger: log})
			if err != nil {
				return err
			}
			lctx, stop := g.session(ctx, cl.Name)
			defer stop(nil)
			watch := newPollWatch(mgr.Scaler(cl.Name, session), time.Now())
			go func() {
				tick := time.NewTicker(5 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-lctx.Done():
						return
					case <-tick.C:
						l.SetMaxRunners(mgr.JobCapacity(cl.Name))
						if watch.stalled(time.Now(), pollStall) {
							stop(errStalled)
							return
						}
					}
				}
			}()
			log.Info("listening", "scaleSet", g.scaleSetName(cl), "id", id)
			mgr.Connected(cl.Name)
			err = l.Run(lctx, watch)
			if cause := context.Cause(lctx); ctx.Err() == nil && (cause == errResumed || cause == errStalled) {
				return cause
			}
			return err
		}()
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errResumed) {
			// The session is new at once; GitHub was fine all along.
			log.Info("listener reconnects after standby")
			continue
		}
		reason := connectReason(err)
		mgr.Disconnected(cl.Name, reason)
		log.Warn("listener stopped, retrying in 30 s", "reason", reason, "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
		}
	}
}

// session starts the context of a class's listener session; resumed ends it early.
func (g *github) session(ctx context.Context, class string) (context.Context, context.CancelCauseFunc) {
	lctx, stop := context.WithCancelCause(ctx)
	g.mu.Lock()
	g.sessions[class] = stop
	g.mu.Unlock()
	return lctx, func(cause error) {
		stop(cause)
		if cause == nil {
			g.mu.Lock()
			delete(g.sessions, class)
			g.mu.Unlock()
		}
	}
}

// connectReason names why a listener lost GitHub in a few words that are safe to show on the
// overview page; the full error stays in the log.
func connectReason(err error) string {
	var rate *scaleset.RateLimitError
	var netErr net.Error
	switch {
	case err == nil:
		return "the session ended"
	case errors.Is(err, errPublic):
		return "public repository: refused unless the class sets allowPublicRepository (SECURITY.md)"
	case errors.Is(err, scaleset.UnauthorizedError):
		return "GitHub rejected the token (expired, revoked or wrong)"
	case errors.As(err, &rate):
		return "GitHub rate limit"
	case errors.Is(err, scaleset.NotFoundError):
		return "repository or runner group not found (or the token cannot see it)"
	case errors.Is(err, scaleset.ConflictError):
		return "another scheduler holds this scale set's session (same machine name twice?)"
	case strings.Contains(err.Error(), `status="403`):
		return "GitHub refused the token (missing permission: Administration read and write)"
	case errors.Is(err, errStalled):
		return "GitHub's long poll stopped answering"
	case errors.As(err, &netErr), errors.Is(err, context.DeadlineExceeded):
		return "GitHub not reachable"
	default:
		return "error, see the scheduler's log"
	}
}
