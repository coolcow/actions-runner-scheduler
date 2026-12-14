// Package view is the overview of all schedulers (docs/coordinator.md "The overview"): every scheduler
// reports its state here (POST /api/report with its machine's token), so a new host shows up by
// itself, and the page shows them together. It needs neither Docker nor a GitHub token, so it
// can run on a small service host; only its optional REST API (package api, docs/api.md) may
// hold a GitHub token to change overrides.
package view

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/update"
)

//go:embed static
var static embed.FS

// Config is the JSON configuration of the overview.
type Config struct {
	Listen string `json:"listen"`
	// TokenEnv names the environment variable with the overview's secret (default
	// RUNNER_SCHEDULER_REPORT_TOKEN). Machines never get it: each gets its own token derived from
	// it and its name (HostToken, `-view view.json -token <name>`).
	TokenEnv string `json:"tokenEnv"`
	// Revoked lists machine names whose tokens are no longer accepted.
	Revoked []string `json:"revoked,omitempty"`
	// StaleSeconds without a report make a host count as silent (default 60).
	StaleSeconds int `json:"staleSeconds"`
	// ForgetDays without a report remove a host from the page (default 7).
	ForgetDays int `json:"forgetDays"`
	// MaxHosts bounds how many hosts the overview keeps (default 64).
	MaxHosts int `json:"maxHosts"`
	// ProjectURL is the source link in the page footer (default: the build's project URL).
	ProjectURL string `json:"projectUrl"`
	// Alert, when set, posts a message when a host falls silent, jobs wait long, a class does not
	// reach GitHub, runners fail to start or a job runs out of memory, and when it is over.
	Alert *Alert `json:"alert,omitempty"`
	// Updates shows an Update button on hosts that run another scheduler than this page and
	// have `update` in their host.json (docs/updates.md). Off by default: the page is
	// otherwise read-only, and the button lets anyone who reaches it update the hosts.
	Updates bool `json:"updates"`
	// API, when set, serves the REST API at /api/v1 (docs/api.md).
	API *API `json:"api,omitempty"`
	// GitHubApp, when set, lets the machines sign in to GitHub through the coordinator: it
	// keeps the app's key and hands each machine short-lived tokens (docs/configuration.md "Sign in through the overview"). It needs central.
	GitHubApp *GitHubApp `json:"githubApp,omitempty"`
	// Central, when set, is the coordinator beside the overview (`-coordinator`, its own
	// process): it keeps the configuration of the machines that have `coordinator` in their
	// host.json and, with githubApp, the app's key (docs/coordinator.md "Configure in one place"). The
	// overview holds neither; it forwards the machines' and the settings' requests to it.
	// In view.json it is "coordinator"; "central", its first name, is still read.
	Central *CentralConfig `json:"coordinator,omitempty"`
	// SelfUpdate lets the updater beside the overview keep the overview, the coordinator and the
	// MCP server up to date (docs/updates.md "The overview's own update").
	SelfUpdate *SelfUpdate `json:"selfUpdate,omitempty"`
	// OldCentral is "central", the first name of "coordinator".
	OldCentral *CentralConfig `json:"central,omitempty"`
}

// OverridesAtCoordinator says whether the coordinator keeps the priority overrides: there is a
// coordinator, and api.overrides names no repository at GitHub instead (docs/overrides.md).
func (c *Config) OverridesAtCoordinator() bool {
	return c.Central != nil && (c.API == nil || c.API.Overrides == nil)
}

// CentralConfig is the coordinator: where it listens, where the overview reaches it and
// where it keeps the machines' configuration.
type CentralConfig struct {
	// Listen is the coordinator's address (default ":8081").
	Listen string `json:"listen,omitempty"`
	// URL is where the overview reaches the coordinator (default http://coordinator:8081, the
	// service of compose.view.yml).
	URL string `json:"url,omitempty"`
	// Dir is a writable directory of the coordinator (default
	// /var/lib/arsch).
	Dir string `json:"dir"`
	// OwnConfigNodes lets nodes whose configuration the coordinator does not keep (their
	// host.json holds their classes) get GitHub tokens for any repository the app is installed
	// on and offer any class for coordination. Off by default: a node's token then reaches only
	// the repositories and classes of the configuration kept here, so a stolen or invented
	// token gets nothing else (docs/threat-model.md T11).
	OwnConfigNodes bool `json:"ownConfigNodes,omitempty"`
}

// GitHubApp is the GitHub App whose key the coordinator holds for the machines.
type GitHubApp struct {
	// ClientID is the app's client ID (or its numeric app ID).
	ClientID string `json:"clientId"`
	// InstallationID names one installation for all tokens; 0 finds it per repository owner.
	InstallationID int64 `json:"installationId,omitempty"`
	// PrivateKeyFile is the path of the app's private key (.pem), mounted read-only.
	PrivateKeyFile string `json:"privateKeyFile"`
}

// Load reads and checks a configuration file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse checks a configuration and fills in the defaults.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("view config: %w", err)
	}
	if c.OldCentral != nil {
		if c.Central != nil {
			return nil, errors.New(`view config: "central" is the old name of "coordinator": keep one of them`)
		}
		c.Central, c.OldCentral = c.OldCentral, nil
	}
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.TokenEnv == "" {
		c.TokenEnv = "RUNNER_SCHEDULER_REPORT_TOKEN"
	}
	if c.StaleSeconds <= 0 {
		c.StaleSeconds = 60
	}
	if c.ForgetDays <= 0 {
		c.ForgetDays = 7
	}
	if c.MaxHosts <= 0 {
		c.MaxHosts = 64
	}
	if c := c.Central; c != nil {
		c.Dir = cmp.Or(c.Dir, "/var/lib/arsch")
		c.Listen = cmp.Or(c.Listen, ":8081")
		c.URL = cmp.Or(c.URL, "http://coordinator:8081")
		if u, err := url.Parse(c.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
			return nil, errors.New("view config: central.url must be an http(s) URL without a path")
		}
	}
	if c.GitHubApp != nil && c.Central == nil {
		return nil, errors.New("view config: githubApp needs central: the coordinator holds the app's key")
	}
	if c.API != nil && c.API.PageOverrides && c.API.Overrides == nil && c.Central == nil {
		return nil, errors.New("view config: api.pageOverrides needs api.overrides or the coordinator, where the overrides the page changes live")
	}
	if c.API != nil && c.API.PageConfig && c.Central == nil {
		return nil, errors.New("view config: api.pageConfig needs central, the configuration the page changes")
	}
	if a := c.GitHubApp; a != nil && (strings.TrimSpace(a.ClientID) == "" || a.PrivateKeyFile == "" || a.InstallationID < 0) {
		return nil, errors.New("view config: githubApp needs clientId and privateKeyFile (installationId is optional)")
	}
	if a := c.Alert; a != nil {
		if u, err := url.Parse(a.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, errors.New("view config: alert.url must be an http(s) URL")
		}
		if err := a.check(); err != nil {
			return nil, err
		}
	}
	if c.API != nil {
		if err := c.API.check(); err != nil {
			return nil, err
		}
	}
	if u := c.SelfUpdate; u != nil {
		if err := u.check(c.ProjectURL); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// Host states on the page.
const (
	// HostOK: the host reported within StaleSeconds.
	HostOK = "ok"
	// HostLeft: the manager signed off when it stopped.
	HostLeft = "left"
	// HostOff: a temporary host fell silent without running jobs (a desktop switched off).
	HostOff = "off"
	// HostLost: a permanent host fell silent, or any host fell silent while it ran jobs.
	HostLost = "lost"
)

// Host is one manager as the page sees it.
type Host struct {
	Name     string         `json:"name"`
	Status   string         `json:"status"`
	LastSeen time.Time      `json:"lastSeen"`
	State    *manager.State `json:"state,omitempty"`
	// load is the host's history for the graphs (GET /api/history).
	load series
	// UpdateRequested: someone pressed Update and the host has not taken it yet.
	UpdateRequested bool `json:"updateRequested,omitempty"`
	request         string
}

// Overview is the JSON answer of GET /api/hosts.
type Overview struct {
	Time           time.Time `json:"time"`
	RefreshSeconds int       `json:"refreshSeconds"`
	Demo           bool      `json:"demo,omitempty"`
	Hosts          []Host    `json:"hosts"`
	// Version and ProjectURL of the overview itself, for the footer.
	Version    string `json:"version"`
	ProjectURL string `json:"projectUrl"`
	// SchedulerVersion is the last commit that changed the scheduler (not this page) in the
	// build of the page; a host on another one needs an update. Empty when the build did not say.
	SchedulerVersion string `json:"schedulerVersion,omitempty"`
	// Updates: the page offers the Update button (Config.Updates).
	Updates bool `json:"updates,omitempty"`
	// Overrides: the page can set and end overrides (api.pageOverrides), at /api/overrides.
	Overrides bool `json:"overrides,omitempty"`
	// Config: the page can read and change the machines' configuration (api.pageConfig), at
	// /api/config.
	Config bool `json:"config,omitempty"`
	// Services are the overview's own services and their updates; ServicesUpdates says that
	// the page may ask for one (POST /api/services/update).
	Services        *Services `json:"services,omitempty"`
	ServicesUpdates bool      `json:"servicesUpdates,omitempty"`
}

// Meta is what the page says about itself.
type Meta struct {
	Version          string
	SchedulerVersion string
	ProjectURL       string
	// Overrides: the page offers its override form, served at /api/overrides by the REST API's
	// Page handler (api.pageOverrides).
	Overrides bool
	// Config: the page offers its settings, served at /api/config (api.pageConfig).
	Config bool
}

// Source yields the current overview.
type Source interface {
	Overview() Overview
}

// Registry keeps the last report of every host; a host registers by reporting.
type Registry struct {
	// Meta is the page's own build, named to the hosts in the answer to every report: the
	// version an update brings them to.
	Meta  Meta
	cfg   *Config
	token string
	now   func() time.Time
	mu    sync.Mutex
	hosts map[string]*Host
	// stack is the last report of the overview's updater, stackSeen when it came and
	// stackRequest a pending request to update; coordinator what the coordinator said last.
	stack        *update.StackReport
	stackSeen    time.Time
	stackRequest string
	coordinator  ServiceVersion
	journal      *journal
	// changes tells the page's event streams of every change.
	changes changes
}

// NewRegistry creates an empty registry that accepts reports carrying token.
func NewRegistry(cfg *Config, token string) *Registry {
	return &Registry{cfg: cfg, token: token, now: time.Now, hosts: map[string]*Host{}, journal: newJournal()}
}

var hostName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidHostName says whether a machine name can report (lower case, digits, -).
func ValidHostName(name string) bool { return hostName.MatchString(name) }

// OverviewKeyHeader carries OverviewKey from the overview to the coordinator.
const OverviewKeyHeader = "X-Overview-Key"

// OverviewKey is what the overview adds to the page's settings it forwards to the coordinator,
// which shares the secret: those requests carry no token, and the coordinator accepts them only
// with it. It is derived differently from every other token.
func OverviewKey(secret string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("overview-to-coordinator"))
	return hex.EncodeToString(m.Sum(nil))
}

// HostToken is the report token of one machine: "<name>.<HMAC-SHA256 of the name>", keyed with
// the overview's secret. The overview needs no list of tokens, and a machine cannot report under
// another name.
func HostToken(secret, host string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("report:" + host))
	return host + "." + hex.EncodeToString(m.Sum(nil))
}

// Authenticate checks a machine's report token: its name and http.StatusOK, or
// http.StatusUnauthorized (no valid token) or http.StatusForbidden (revoked).
func (r *Registry) Authenticate(req *http.Request) (string, int) {
	auth := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	host, _, _ := strings.Cut(auth, ".")
	if r.token == "" || !hostName.MatchString(host) ||
		subtle.ConstantTimeCompare([]byte(auth), []byte(HostToken(r.token, host))) != 1 {
		return "", http.StatusUnauthorized
	}
	if slices.Contains(r.cfg.Revoked, host) {
		return host, http.StatusForbidden
	}
	return host, http.StatusOK
}

// maxReport bounds a report. A host with dozens of classes and a full decision log sends a few
// hundred kilobytes.
const maxReport = 2 << 20

// ServeHTTP accepts POST /api/report: one manager state, authenticated with its machine's token.
func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	host, status := r.Authenticate(req)
	switch status {
	case http.StatusUnauthorized:
		http.Error(w, "unauthorized", status)
		return
	case http.StatusForbidden:
		http.Error(w, "token revoked", status)
		return
	}
	var st manager.State
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxReport)).Decode(&st); err != nil {
		http.Error(w, "bad state", http.StatusBadRequest)
		return
	}
	if st.Host != host {
		http.Error(w, "token is for another host", http.StatusForbidden)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forget()
	h, ok := r.hosts[st.Host]
	if !ok {
		if len(r.hosts) >= r.cfg.MaxHosts {
			http.Error(w, "too many hosts", http.StatusTooManyRequests)
			return
		}
		h = &Host{Name: st.Host}
		r.hosts[st.Host] = h
	}
	h.LastSeen, h.State = r.now(), &st
	h.load.add(&st, h.LastSeen)
	if st.Update != nil && st.Update.Request == h.request {
		h.request = "" // taken
	}
	r.changes.notify()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(update.Order{Version: r.Meta.Version, SchedulerVersion: r.Meta.SchedulerVersion, Request: h.request,
		Auto: r.cfg.SelfUpdate != nil && r.cfg.SelfUpdate.Nodes})
}

// Errors of RequestUpdate.
var (
	ErrUnknownHost = errors.New("unknown host")
	ErrNoUpdate    = errors.New("host does not update from the overview (no update in its host.json)")
)

// RequestUpdate asks a host to update to this page's version; the host gets the request with
// the answer to its next report.
func (r *Registry) RequestUpdate(host string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.hosts[host]
	if !ok || h.State == nil {
		return ErrUnknownHost
	}
	if h.State.Update == nil {
		return ErrNoUpdate
	}
	h.request = strconv.FormatInt(r.now().UnixNano(), 36)
	r.changes.notify()
	return nil
}

// forget drops temporary or signed-off hosts silent for longer than ForgetDays; a permanent host
// that falls silent stays as a fault. The caller holds r.mu.
func (r *Registry) forget() {
	limit := time.Duration(r.cfg.ForgetDays) * 24 * time.Hour
	for n, h := range r.hosts {
		if (temporary(h.State) || h.State.Leaving) && r.now().Sub(h.LastSeen) > limit {
			delete(r.hosts, n)
		}
	}
}

func temporary(st *manager.State) bool { return st != nil && st.Lifetime == config.LifetimeTemporary }

// Overview returns the known hosts sorted by name, each with its status.
func (r *Registry) Overview() Overview {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forget()
	now := r.now()
	o := Overview{Time: now, RefreshSeconds: 10, Hosts: []Host{}}
	for _, h := range r.hosts {
		c := *h
		c.UpdateRequested = h.request != ""
		silent := now.Sub(h.LastSeen) > time.Duration(r.cfg.StaleSeconds)*time.Second
		switch {
		case h.State.Leaving:
			c.Status = HostLeft
		case !silent:
			c.Status = HostOK
		case temporary(h.State) && !busy(h.State):
			c.Status = HostOff
		default:
			c.Status = HostLost
		}
		o.Hosts = append(o.Hosts, c)
	}
	sort.Slice(o.Hosts, func(i, j int) bool { return o.Hosts[i].Name < o.Hosts[j].Name })
	o.Services = r.services()
	return o
}

func busy(st *manager.State) bool {
	if st == nil {
		return false
	}
	for _, c := range st.Classes {
		if c.Busy > 0 {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// Requester takes the Update button's requests (Registry).
type Requester interface {
	RequestUpdate(host string) error
}

// contentPolicy lets the page load its own script, style sheet and fonts and talk to its own server,
// and nothing else: no inline script, no other origin, no frame around it. The page builds its
// DOM without HTML strings, so this is the second line of defence against text from a workflow
// (a job or repository name) that tries to be markup.
const contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// secure adds the headers every answer of the overview carries.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, req)
	})
}

// asset serves one embedded file of the page. The browser asks every time (no-cache) and gets
// it again only when the build changed.
func asset(name, contentType string) http.HandlerFunc {
	b, err := static.ReadFile("static/" + name)
	if err != nil {
		panic(err) // the file is part of the build
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", etag)
		if req.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(b)
	}
}

// FromPage tells whether a request that changes something comes from the page itself: a
// cross-site form cannot set X-Requested-By, and a cross-site fetch with it needs a CORS
// preflight that this server never allows.
func FromPage(req *http.Request) bool {
	site := req.Header.Get("Sec-Fetch-Site")
	return req.Header.Get("X-Requested-By") == "overview" && (site == "" || site == "same-origin")
}

// Handler serves the page (/ with app.js, app.css, its fonts and what installs it as an app: the manifest
// and its icons), its data (/api/hosts), the load over time
// (/api/history, when src keeps it), a health check (/healthz), when report is set the report
// endpoint POST /api/report, and when updates is set the Update button's
// POST /api/hosts/{name}/update. The endpoints under /api here belong to the page and carry no
// token check: the page is meant to sit behind a login. Programs use the REST API (package api),
// which also serves the page's override form (api.Server.Page).
func Handler(src Source, report http.Handler, updates Requester, meta Meta) http.Handler {
	mux := http.NewServeMux()
	if report != nil {
		mux.Handle("POST /api/report", report)
	}
	if updates != nil {
		mux.HandleFunc("POST /api/hosts/{name}/update", func(w http.ResponseWriter, req *http.Request) {
			if !FromPage(req) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			switch err := updates.RequestUpdate(req.PathValue("name")); {
			case errors.Is(err, ErrUnknownHost):
				http.Error(w, err.Error(), http.StatusNotFound)
			case err != nil:
				http.Error(w, err.Error(), http.StatusConflict)
			default:
				w.WriteHeader(http.StatusAccepted)
			}
		})
	}
	if reg, ok := report.(*Registry); ok && reg.cfg.SelfUpdate != nil {
		mux.HandleFunc("POST "+ServicesReportPath, reg.ServeServicesReport)
	}
	services, _ := updates.(ServicesRequester)
	if services != nil {
		mux.HandleFunc("POST /api/services/update", func(w http.ResponseWriter, req *http.Request) {
			if !FromPage(req) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if err := services.RequestServicesUpdate(); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		})
	}
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, _ *http.Request) {
		o := src.Overview()
		o.Version, o.ProjectURL, o.SchedulerVersion = meta.Version, meta.ProjectURL, meta.SchedulerVersion
		o.Updates = updates != nil
		o.Overrides = meta.Overrides
		o.Config = meta.Config
		o.ServicesUpdates = services != nil && o.Services != nil && o.Services.Updater != nil
		writeJSON(w, o)
	})
	if hs, ok := src.(HistorySource); ok {
		mux.HandleFunc("GET /api/history", serveHistory(hs))
	}
	if js, ok := src.(JournalSource); ok {
		mux.HandleFunc("GET /api/journal", serveJournal(js))
	}
	if ls, ok := src.(Live); ok {
		mux.HandleFunc("GET /api/events", serveEvents(ls))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /{$}", asset("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /app.js", asset("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /app.css", asset("app.css", "text/css; charset=utf-8"))
	for _, f := range []string{"inter", "manrope", "jetbrains-mono"} {
		mux.HandleFunc("GET /fonts/"+f+".woff2", asset("fonts/"+f+".woff2", "font/woff2"))
	}
	// What a browser needs to install the page as an app. Behind a login the page asks for the
	// manifest with its cookies (crossorigin="use-credentials"), so these stay behind the login too.
	mux.HandleFunc("GET /manifest.webmanifest", asset("manifest.webmanifest", "application/manifest+json"))
	mux.HandleFunc("GET /icon.svg", asset("icon.svg", "image/svg+xml"))
	for _, png := range []string{"icon-192.png", "icon-512.png", "icon-maskable-512.png", "apple-touch-icon.png"} {
		mux.HandleFunc("GET /"+png, asset(png, "image/png"))
	}
	return secure(mux)
}
