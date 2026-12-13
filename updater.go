package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
	"github.com/coolcow/actions-runner-scheduler/internal/runtime"
	"github.com/coolcow/actions-runner-scheduler/internal/update"
	"github.com/coolcow/actions-runner-scheduler/internal/version"
	"github.com/coolcow/actions-runner-scheduler/internal/view"
)

// Environment of the overview's updater (docs/updates.md "The overview's own update").
const (
	// updaterTokenEnv is its token, made like a node's: view -token updater.
	updaterTokenEnv = "RUNNER_SCHEDULER_REPORT_TOKEN"
	// updaterGitHubEnv is an optional token that may read the source repository; without it the
	// updater gets one from the coordinator's GitHub App, or reads a public repository without.
	updaterGitHubEnv = "RUNNER_SCHEDULER_GITHUB_TOKEN"
	// updaterRegistryEnv is an optional token that may pull private images.
	updaterRegistryEnv = "RUNNER_SCHEDULER_REGISTRY_TOKEN"
	// updaterAPIEnv is the GitHub API, for GitHub Enterprise Server; default https://api.github.com.
	updaterAPIEnv = "RUNNER_SCHEDULER_GITHUB_API"
)

// stackImages are the published images an updater keeps up to date, by their last path
// element: the overview with the coordinator, the MCP server and the updater itself. The
// scheduler of a node in the same project updates itself.
var stackImages = []string{"actions-runner-scheduler-view", "actions-runner-scheduler-mcp", "actions-runner-scheduler-updater"}

// How often the updater reports to the overview.
const updaterReportEvery = 30 * time.Second

// runStackUpdater is the overview's updater: -updater <overview URL>. It runs in the compose
// project of the overview with the Docker socket, reports what the services run and the newest
// version at GitHub to the overview, and updates them all together when the overview's
// configuration says auto or someone asks on the page or through the API.
func runStackUpdater(overview string, only string, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	token := os.Getenv(updaterTokenEnv)
	if token == "" {
		return fmt.Errorf("environment variable %s is empty: the updater's token (view -token updater)", updaterTokenEnv)
	}
	overview = strings.TrimSuffix(overview, "/")
	d := runtime.Docker{}
	self, err := d.FindSelf(ctx)
	if err != nil {
		return err
	}
	var filter []string
	if only != "" {
		filter = strings.Split(only, ",")
	}
	s := &stackUpdater{overview: overview, token: token, docker: d, self: self, only: filter, log: log,
		client: &http.Client{Timeout: 20 * time.Second}, broker: updaterBroker(overview, token)}
	s.updater = &update.Updater{Current: version.Get(), Log: log.With("part", "update"),
		Check: func(ctx context.Context, from, target string) (string, error) {
			return s.github().Check(ctx, from, target)
		},
		Newer: func(ctx context.Context, from, target string) (bool, error) {
			return s.github().Newer(ctx, from, target)
		},
		Apply: s.apply,
	}
	resumeUpdate(ctx, d, s.updater, log)
	log.Info("updater started", "overview", overview, "project", self.Project, "version", version.Get())
	return s.run(ctx)
}

// updaterBroker asks the overview for GitHub tokens, at its token endpoint (which forwards to
// the coordinator).
func updaterBroker(overview, token string) *ghapp.Broker {
	return &ghapp.Broker{URL: strings.TrimSuffix(overview, "/") + ghapp.TokenPath, HostToken: token}
}

type stackUpdater struct {
	overview, token string
	docker          runtime.Docker
	self            runtime.Self
	only            []string
	client          *http.Client
	broker          *ghapp.Broker
	updater         *update.Updater
	log             *slog.Logger

	gh        atomic.Pointer[update.GitHub]
	available *update.Available
	problem   string
	looked    time.Time
	lastAsked string
}

// github is the source repository the overview named last.
func (s *stackUpdater) github() *update.GitHub {
	if g := s.gh.Load(); g != nil {
		return g
	}
	return &update.GitHub{}
}

// setRepo points the updater at the repository of the overview's answer.
func (s *stackUpdater) setRepo(repo string) {
	if g := s.gh.Load(); g != nil && g.Repo == repo {
		return
	}
	g := &update.GitHub{Repo: repo, API: os.Getenv(updaterAPIEnv)}
	if t := os.Getenv(updaterGitHubEnv); t != "" {
		g.Token = t
	} else {
		g.TokenFunc = s.broker.For(ghapp.PurposeRead, repo)
	}
	s.gh.Store(g)
}

func (s *stackUpdater) run(ctx context.Context) error {
	tick := time.NewTicker(updaterReportEvery)
	defer tick.Stop()
	for {
		if err := s.round(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("updater round failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// round reports to the overview and acts on its answer.
func (s *stackUpdater) round(ctx context.Context) error {
	services, err := s.services(ctx)
	if err != nil {
		return err
	}
	order, err := s.report(ctx, services)
	if err != nil {
		return err
	}
	if !update.ValidRepo(order.Repo) {
		return fmt.Errorf("the overview names no source repository (%q)", order.Repo)
	}
	s.setRepo(order.Repo)
	every := time.Duration(cmp.Or(order.IntervalMinutes, 15)) * time.Minute
	asked := order.Request != "" && order.Request != s.lastAsked
	if asked || lookAgain(time.Since(s.looked), every, s.problem != "") {
		s.looked = time.Now()
		s.lastAsked = order.Request
		a, err := s.github().Latest(ctx, order.Follow, s.looked)
		if err != nil {
			s.problem = err.Error()
			s.log.Warn("newest version not found", "follow", order.Follow, "error", err)
		} else {
			if s.available == nil || s.available.Commit != a.Commit {
				s.log.Info("newest version", "version", a.Version, "checks", a.Checks)
			}
			s.available, s.problem = a, ""
		}
	}
	if s.available != nil {
		s.updater.Handle(ctx, update.Order{Version: s.available.Version, Request: order.Request, Auto: order.Auto})
	}
	return nil
}

// lookAgainAfterProblem is how soon the updater asks GitHub again after a failed look: a
// coordinator or overview that was restarting answers again within a minute or two.
const lookAgainAfterProblem = time.Minute

// lookAgain says whether the updater asks GitHub for the newest version again, since it last
// looked: after every, or soon after a failed look.
func lookAgain(since, every time.Duration, failed bool) bool {
	return since >= every || (failed && since >= lookAgainAfterProblem)
}

// services lists the services of the project the updater keeps up to date.
func (s *stackUpdater) services(ctx context.Context) ([]runtime.ServiceContainer, error) {
	all, err := s.docker.ProjectServices(ctx, s.self.Project)
	if err != nil {
		return nil, err
	}
	var mine []runtime.ServiceContainer
	for _, c := range all {
		if len(s.only) > 0 && !slices.Contains(s.only, c.Service) && c.Service != s.self.Service {
			continue
		}
		if len(s.only) == 0 && !slices.Contains(stackImages, path.Base(update.Repository(c.ImageName))) && c.Service != s.self.Service {
			continue
		}
		mine = append(mine, c)
	}
	return mine, nil
}

// report sends the state to the overview and returns its answer.
func (s *stackUpdater) report(ctx context.Context, services []runtime.ServiceContainer) (update.StackOrder, error) {
	r := update.StackReport{Version: version.Get(), Available: s.available, Problem: s.problem, Update: s.updater.Status(),
		Services: []update.Service{}}
	for _, c := range services {
		r.Services = append(r.Services, update.Service{Name: c.Service, Image: c.ImageName, Version: update.Short(c.Revision)})
	}
	body, _ := json.Marshal(r)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.overview+view.ServicesReportPath, bytes.NewReader(body))
	if err != nil {
		return update.StackOrder{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return update.StackOrder{}, fmt.Errorf("report to the overview: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return update.StackOrder{}, fmt.Errorf("report to the overview: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var o update.StackOrder
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&o); err != nil {
		return update.StackOrder{}, fmt.Errorf("answer of the overview: %w", err)
	}
	return o, nil
}

// apply runs the helper container for all services at once.
func (s *stackUpdater) apply(ctx context.Context, j update.Job) error {
	services, err := s.services(ctx)
	if err != nil {
		return err
	}
	// The updater goes last: when Compose replaces it, the helper goes on alone.
	slices.SortStableFunc(services, func(a, b runtime.ServiceContainer) int {
		return cmp.Compare(boolInt(a.Service == s.self.Service), boolInt(b.Service == s.self.Service))
	})
	var names, images, locals, previous []string
	for _, c := range services {
		if strings.Contains(c.ImageName, ",") || strings.Contains(c.Image, ",") {
			return fmt.Errorf("the image name of %s has a comma", c.Service)
		}
		names = append(names, c.Service)
		images = append(images, update.ImageRef(update.Repository(c.ImageName), j.Version))
		locals = append(locals, c.ImageName)
		previous = append(previous, c.Image)
	}
	if len(names) == 0 {
		return errors.New("no service to update")
	}
	args := []string{"-image", strings.Join(images, ","), "-revision", j.Commit, "-local", strings.Join(locals, ","),
		"-previous", strings.Join(previous, ","), "-dir", s.self.Dir, "-project", s.self.Project,
		"-service", strings.Join(names, ","), "-files", strings.Join(s.self.Files, ","), "-prune"}
	// Detached from ctx: the helper goes on when Compose replaces this container.
	return s.docker.RunUpdate(context.WithoutCancel(ctx), s.self, update.TokenEnv, os.Getenv(updaterRegistryEnv), j.Version, j.Request, args)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
