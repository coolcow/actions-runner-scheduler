package view

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/update"
	"github.com/coolcow/actions-runner-scheduler/internal/version"
)

// SelfUpdate is the overview's own update in view.json: an updater in the overview's compose
// project (actions-runner-scheduler -updater) reports here and updates the overview, the
// coordinator and the MCP server together.
type SelfUpdate struct {
	// Updater is the name of the updater's token (view -token <name>); default "updater". Only
	// that token may report the services and take requests.
	Updater string `json:"updater,omitempty"`
	// Auto updates whenever a newer version is out; without it, only on request (the page's
	// Update button with "updates": true, or the API).
	Auto bool `json:"auto"`
	// Follow is what counts as newer: "releases" (default), the latest release, or "main", the
	// newest commit on main whose checks all passed.
	Follow string `json:"follow,omitempty"`
	// Repo is the source repository (owner/repo); default the one of projectUrl.
	Repo string `json:"repo,omitempty"`
	// IntervalMinutes is how often the updater looks at GitHub; default 15.
	IntervalMinutes int `json:"intervalMinutes,omitempty"`
	// Nodes asks every node that updates from the overview (update in its configuration) to
	// follow the overview's version by itself, as with update.auto.
	Nodes bool `json:"nodes,omitempty"`
}

func (u *SelfUpdate) check(projectURL string) error {
	u.Updater = cmp.Or(u.Updater, "updater")
	u.Follow = cmp.Or(u.Follow, update.FollowReleases)
	if u.Repo == "" {
		if p, err := url.Parse(cmp.Or(projectURL, version.ProjectURL)); err == nil && p.Host == "github.com" {
			u.Repo = strings.Trim(p.Path, "/")
		}
	}
	if u.IntervalMinutes == 0 {
		u.IntervalMinutes = 15
	}
	switch {
	case !ValidHostName(u.Updater):
		return errors.New("view config: selfUpdate.updater must be a name like a node's (a-z, 0-9, -)")
	case u.Follow != update.FollowReleases && u.Follow != update.FollowMain:
		return errors.New(`view config: selfUpdate.follow must be "releases" or "main"`)
	case !update.ValidRepo(u.Repo):
		return errors.New("view config: selfUpdate.repo must be <owner>/<repo>")
	case u.IntervalMinutes < 1 || u.IntervalMinutes > 24*60:
		return errors.New("view config: selfUpdate.intervalMinutes must be between 1 and 1440")
	}
	return nil
}

// SelfUpdateWarning says what is risky about the overview's own update as configured, for the
// start-up log; "" when it updates only on request.
func SelfUpdateWarning(u *SelfUpdate) string {
	switch {
	case u == nil || (!u.Auto && !u.Nodes):
		return ""
	case u.Follow == update.FollowMain:
		return "automatic updates follow main: every merge to main reaches this installation without anyone asking, " +
			"and a bug that does not stop a service from starting is not rolled back (README.md \"Before you switch it on\")"
	default:
		return "automatic updates are on: every release reaches this installation without anyone asking " +
			"(README.md \"Before you switch it on\")"
	}
}

// ServicesReportPath is where the overview's updater reports.
const ServicesReportPath = "/api/services/report"

// Services is the overview's own part of the installation, as GET /api/hosts and the API show
// it: the versions of the overview and the coordinator and, with an updater, what it runs, the
// newest version at GitHub and how the last update went.
type Services struct {
	Overview    ServiceVersion  `json:"overview"`
	Coordinator *ServiceVersion `json:"coordinator,omitempty"`
	Updater     *UpdaterState   `json:"updater,omitempty"`
}

// ServiceVersion is the build of one service.
type ServiceVersion struct {
	Version string `json:"version,omitempty"`
	// Reachable: the overview reached it the last time it asked (Checked); coordinator only.
	Reachable *bool      `json:"reachable,omitempty"`
	Checked   *time.Time `json:"checked,omitempty"`
	// Differs: it runs another build than the overview.
	Differs bool `json:"differs,omitempty"`
}

// UpdaterState is the last report of the updater.
type UpdaterState struct {
	update.StackReport
	LastSeen time.Time `json:"lastSeen"`
	// Status is HostOK while the updater reports, HostLost when it fell silent.
	Status string `json:"status"`
	// Auto and Follow are the configuration it follows (selfUpdate).
	Auto   bool   `json:"auto"`
	Follow string `json:"follow"`
	// Newer: the newest version is ahead of what runs, so an update would bring something.
	Newer bool `json:"newer"`
	// UpdateRequested: someone asked for an update that the updater has not taken yet.
	UpdateRequested bool `json:"updateRequested,omitempty"`
}

// ErrNoUpdater: the overview has no updater that could take a request.
var ErrNoUpdater = errors.New("no updater reports to this overview (selfUpdate in view.json, and the updater beside the overview)")

// ServicesRequester takes requests to update the overview's own services.
type ServicesRequester interface {
	RequestServicesUpdate() error
}

// ServeServicesReport accepts POST /api/services/report from the updater, and answers with what
// it should follow and the pending request.
func (r *Registry) ServeServicesReport(w http.ResponseWriter, req *http.Request) {
	su := r.cfg.SelfUpdate
	if su == nil {
		http.Error(w, "selfUpdate is not configured in view.json", http.StatusNotFound)
		return
	}
	name, status := r.Authenticate(req)
	switch {
	case status == http.StatusUnauthorized:
		http.Error(w, "unauthorized", status)
		return
	case status == http.StatusForbidden:
		http.Error(w, "token revoked", status)
		return
	case name != su.Updater:
		http.Error(w, "only the updater ("+su.Updater+") reports the services", http.StatusForbidden)
		return
	}
	var rep update.StackReport
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 256<<10)).Decode(&rep); err != nil {
		http.Error(w, "bad report", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	r.stack, r.stackSeen = &rep, r.now()
	if rep.Update.Request != "" && rep.Update.Request == r.stackRequest {
		r.stackRequest = "" // taken
	}
	r.changes.notify()
	order := update.StackOrder{Auto: su.Auto, Follow: su.Follow, Repo: su.Repo, IntervalMinutes: su.IntervalMinutes, Request: r.stackRequest}
	r.mu.Unlock()
	writeJSON(w, order)
}

// RequestServicesUpdate asks the updater to update the overview's services to the newest
// version; it takes the request with its next report.
func (r *Registry) RequestServicesUpdate() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg.SelfUpdate == nil || r.stack == nil {
		return ErrNoUpdater
	}
	r.stackRequest = strconv.FormatInt(r.now().UnixNano(), 36)
	r.changes.notify()
	return nil
}

// services is Overview().Services. The caller holds r.mu.
func (r *Registry) services() *Services {
	s := &Services{Overview: ServiceVersion{Version: r.Meta.Version}}
	if r.cfg.Central != nil {
		c := r.coordinator
		c.Differs = c.Version != "" && c.Version != r.Meta.Version
		s.Coordinator = &c
	}
	if r.stack != nil && r.cfg.SelfUpdate != nil {
		u := &UpdaterState{StackReport: *r.stack, LastSeen: r.stackSeen, Status: HostOK,
			Auto: r.cfg.SelfUpdate.Auto, Follow: r.cfg.SelfUpdate.Follow, UpdateRequested: r.stackRequest != ""}
		if r.now().Sub(r.stackSeen) > max(time.Duration(r.cfg.StaleSeconds)*time.Second, 2*time.Minute) {
			u.Status = HostLost
		}
		if c := u.Update.Compared; c != nil && u.Available != nil && c.Version == u.Available.Version {
			u.Newer = c.Newer
		}
		s.Updater = u
	}
	return s
}

// WatchCoordinator asks the coordinator for its build (GET /version) every interval, for the page.
func (r *Registry) WatchCoordinator(ctx context.Context, base string, every time.Duration) {
	client := &http.Client{Timeout: 5 * time.Second}
	for {
		v, err := coordinatorVersion(ctx, client, strings.TrimSuffix(base, "/")+CoordinatorVersionPath)
		now := r.now()
		ok := err == nil
		r.mu.Lock()
		was := r.coordinator
		r.coordinator.Reachable, r.coordinator.Checked = &ok, &now
		if ok {
			r.coordinator.Version = v
		}
		if was.Reachable == nil || *was.Reachable != ok || was.Version != r.coordinator.Version {
			r.changes.notify()
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// CoordinatorVersionPath is where the coordinator names its build.
const CoordinatorVersionPath = "/version"

// VersionAnswer is the answer of GET /version.
type VersionAnswer struct {
	Version          string `json:"version"`
	SchedulerVersion string `json:"schedulerVersion,omitempty"`
}

func coordinatorVersion(ctx context.Context, c *http.Client, u string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var a VersionAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&a); err != nil {
		return "", err
	}
	return a.Version, nil
}
