// Package api is the REST API of the overview (docs/api.md, openapi.json in this package): the
// state of every host that reports to the overview, the priority overrides and, where the
// overview allows them, update requests, for clients with an API token. Everything a client can
// do goes through it; the MCP server in examples/mcp is one such client.
package api

import (
	"context"
	_ "embed" // the OpenAPI description
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/arsch/internal/central"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/view"
)

// OpenAPI is the description of the API (OpenAPI 3.1, JSON), served at GET /api/v1/openapi.json.
//
//go:embed openapi.json
var OpenAPI []byte

// Prefix is where the API lives; a second version would get its own prefix beside it.
const Prefix = "/api/v1"

// maxBody bounds a request body: an override is a few hundred bytes.
const maxBody = 64 << 10

// Server serves the API. Create it with New.
type Server struct {
	cfg    *view.Config
	secret string
	hosts  view.Source
	// updates takes update requests; nil when the overview does not offer them.
	updates view.Requester
	// overrides is the override file; nil without api.overrides. writable: there is a token to
	// change it with. github is the same file when it lives at GitHub, to say where it is.
	overrides Overrides
	writable  bool
	github    *override.Source
	// store says where the overrides live: "github", "coordinator", or "" in the demo.
	// remote: the coordinator keeps them and the overview forwards their operations there.
	store  string
	remote bool
	meta   view.Meta
	log    *slog.Logger
	// Now is the clock; tests replace it.
	Now func() time.Time

	mux    *http.ServeMux
	routes []Route
	limit  rateLimit
	// change serialises the changes of the override file: read, change, write.
	change sync.Mutex
	// central is the machines' configuration; nil without coordinator in view.json.
	central *central.Store
}

// Overrides is where the override file lives: in a repository at GitHub (override.Source) or,
// for the demo of the overview, in memory. Put writes content over the version sha that Get
// returned and fails with override.ErrConflict when the file changed in between.
type Overrides interface {
	Get(ctx context.Context) (content []byte, sha string, err error)
	Put(ctx context.Context, content []byte, sha, message string) error
}

// Route is one operation of the API: a method on a path, and the token level it needs ("" for
// none).
type Route struct {
	Method, Path, Level string
}

// New builds the API for cfg.API (which must be set) with the overview's secret, its hosts and,
// when the overview offers updates, their requester. githubToken reads and changes the override
// file of api.overrides; empty, the API only reads it.
func New(cfg *view.Config, secret string, hosts view.Source, updates view.Requester, githubToken string, meta view.Meta, log *slog.Logger) *Server {
	s := &Server{cfg: cfg, secret: secret, hosts: hosts, updates: updates, meta: meta, log: log, Now: time.Now,
		mux: http.NewServeMux(), limit: rateLimit{per: cfg.API.RequestsPerMinute, window: time.Minute}}
	if o := cfg.API.Overrides; o != nil {
		s.github = &override.Source{Repo: o.Repo, Branch: o.Branch, Path: o.Path, Token: githubToken}
		s.overrides, s.writable, s.store = s.github, githubToken != "", "github"
	}
	s.limit.now = func() time.Time { return s.Now() }

	s.handle("", map[string]action{"GET": {view.APIRead, s.getInfo}})
	s.handle("/openapi.json", map[string]action{"GET": {"", s.getOpenAPI}})
	s.handle("/hosts", map[string]action{"GET": {view.APIRead, s.getHosts}})
	s.handle("/hosts/{name}", map[string]action{"GET": {view.APIRead, s.getHost}})
	s.handle("/hosts/{name}/update", map[string]action{"POST": {view.APIWrite, s.postUpdate}})
	s.handle("/services", map[string]action{"GET": {view.APIRead, s.getServices}})
	s.handle("/services/update", map[string]action{"POST": {view.APIWrite, s.postServicesUpdate}})
	s.handle("/history", map[string]action{"GET": {view.APIRead, s.getHistory}})
	s.handle("/journal", map[string]action{"GET": {view.APIRead, s.getJournal}})
	s.handle("/metrics", map[string]action{"GET": {view.APIRead, s.getMetrics}})
	s.handle("/overrides", map[string]action{"GET": {view.APIRead, s.getOverrides}})
	s.handle("/overrides/{id}", map[string]action{
		"GET":    {view.APIRead, s.getOverride},
		"PUT":    {view.APIWrite, s.putOverride},
		"DELETE": {view.APIWrite, s.deleteOverride},
	})
	for path, actions := range s.configRoutes() {
		s.handle(path, actions)
	}
	s.mux.HandleFunc(Prefix+"/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "not_found", "no such endpoint; GET "+Prefix+"/openapi.json describes the API")
	})
	return s
}

// PagePrefix is where the overview page reads and changes overrides: one of the page's own
// endpoints, behind the login of the page, not part of the API.
const PagePrefix = "/api/overrides"

// Page serves the overview page's override form (api.pageOverrides): GET /api/overrides lists the
// overrides of the file, PUT and DELETE /api/overrides/{id} set and end one, with the same rules
// and answers as the API. There is no token: the page sits behind a login, and a change must come
// from the page itself (view.FromPage). The changes count as made by the client "page"; the form
// may name a person in by.
func (s *Server) Page() http.Handler {
	page := Client{Name: "page", Level: view.APIWrite}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+PagePrefix, func(w http.ResponseWriter, r *http.Request) { s.getOverrides(w, r, page) })
	change := func(do func(http.ResponseWriter, *http.Request, Client)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !view.FromPage(r) {
				fail(w, http.StatusForbidden, "forbidden_origin", "only the overview page itself may change overrides here")
				return
			}
			do(w, r, page)
		}
	}
	mux.HandleFunc("PUT "+PagePrefix+"/{id}", change(s.putOverride))
	mux.HandleFunc("DELETE "+PagePrefix+"/{id}", change(s.deleteOverride))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// SetOverridesAPI points the override file at another GitHub API base URL (tests).
func (s *Server) SetOverridesAPI(base string) {
	if s.github != nil {
		s.github.API = base
	}
}

// SetOverrides makes the API keep its overrides in o, which it may change, instead of in a file
// at GitHub: the demo of the overview has them in memory.
func (s *Server) SetOverrides(o Overrides) {
	s.overrides, s.writable, s.github, s.store, s.remote = o, true, nil, "", false
}

// KeepOverrides makes the API of the coordinator keep its overrides in o (the coordinator's
// store), which it may change.
func (s *Server) KeepOverrides(o Overrides) {
	s.SetOverrides(o)
	s.store = "coordinator"
}

// OverridesAtCoordinator tells the overview's API that the coordinator keeps the overrides: the
// overview forwards their operations there, and GET /api/v1 says so.
func (s *Server) OverridesAtCoordinator() {
	s.overrides, s.writable, s.github, s.store, s.remote = nil, true, nil, "coordinator", true
}

// Routes lists the operations of the API, sorted by path and method.
func (s *Server) Routes() []Route {
	out := slices.Clone(s.routes)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Method < out[j].Method
	})
	return out
}

// Features says what this API can do, for the start-up log.
func (s *Server) Features() (overrides, writable, updates bool) {
	return s.overrides != nil || s.remote, s.writable, s.updates != nil
}

// Client is who calls: the name and level of its token.
type Client struct {
	Name  string `json:"name"`
	Level string `json:"level"`
}

type action struct {
	// level is the token level the operation needs: "" none, read or write.
	level string
	do    func(w http.ResponseWriter, r *http.Request, c Client)
}

// handle registers the operations of one path (relative to Prefix).
func (s *Server) handle(path string, actions map[string]action) {
	methods := make([]string, 0, len(actions))
	for m, a := range actions {
		methods = append(methods, m)
		s.routes = append(s.routes, Route{Method: m, Path: Prefix + path, Level: a.level})
	}
	if _, ok := actions[http.MethodGet]; ok {
		methods = append(methods, http.MethodHead)
	}
	sort.Strings(methods)
	allow := strings.Join(methods, ", ")
	s.mux.HandleFunc(Prefix+path, func(w http.ResponseWriter, r *http.Request) {
		method := r.Method
		if method == http.MethodHead {
			method = http.MethodGet // net/http leaves the body away
		}
		a, ok := actions[method]
		if !ok {
			w.Header().Set("Allow", allow)
			fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "this endpoint takes "+allow)
			return
		}
		var c Client
		if a.level != "" {
			if c, ok = s.authenticate(w, r); !ok {
				return
			}
			if !view.LevelAtLeast(c.Level, a.level) {
				code := "read_only"
				if a.level == view.APIAdmin {
					code = "not_admin"
				}
				fail(w, http.StatusForbidden, code, "the token of "+c.Name+" has level "+c.Level+"; this needs level "+a.level)
				return
			}
		}
		a.do(w, r, c)
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// The API is for programs. A page from elsewhere must not use it with what a browser sends
	// along: there are no CORS answers, and a request that carries a foreign Origin is refused.
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			fail(w, http.StatusForbidden, "forbidden_origin", "requests from web pages of another origin are not accepted")
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

// authenticate checks the token and the client's request rate; it answers itself when it fails.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (Client, bool) {
	name, level, revoked, ok := s.cfg.APIClient(s.secret, r.Header.Get("Authorization"))
	switch {
	case !ok:
		message := "an API token is required: Authorization: Bearer <token>"
		if r.Header.Get("Authorization") != "" {
			message = "this is not an API token of this overview"
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="api"`)
		fail(w, http.StatusUnauthorized, "unauthorized", message)
		return Client{}, false
	case revoked:
		fail(w, http.StatusForbidden, "token_revoked", "the token of "+name+" was revoked")
		return Client{}, false
	}
	if wait, ok := s.limit.allow(name); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		fail(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("more than %d requests a minute", s.limit.per))
		return Client{}, false
	}
	return Client{Name: name, Level: level}, true
}

// Error is the body of every answer that is not a success.
type Error struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail names what went wrong: Code for programs, Message for people.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func fail(w http.ResponseWriter, status int, code, message string) {
	reply(w, status, Error{ErrorDetail{Code: code, Message: message}})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Info is the answer of GET /api/v1: who the server is, who the caller is and what it may do.
type Info struct {
	Name string `json:"name"`
	// Version is the overview's build; SchedulerVersion the last commit in it that changed the
	// scheduler (a host on another one can be updated).
	Version          string    `json:"version"`
	SchedulerVersion string    `json:"schedulerVersion,omitempty"`
	Time             time.Time `json:"time"`
	Client           Client    `json:"client"`
	// Overrides and Updates say what this server offers; what the caller may do with it is a
	// matter of its token's level.
	Overrides OverridesInfo `json:"overrides"`
	Updates   UpdatesInfo   `json:"updates"`
}

// OverridesInfo says whether the server has an override file and can change it.
type OverridesInfo struct {
	// Enabled: the server reads an override file. Writable: it also has a GitHub token to
	// change it.
	Enabled  bool `json:"enabled"`
	Writable bool `json:"writable"`
	// Store says where the overrides live: "github" (a file in a repository) or "coordinator".
	Store string `json:"store,omitempty"`
	// Repo, Branch and Path name the override file at GitHub.
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path,omitempty"`
	// MaxDurationSeconds is the longest an override may run.
	MaxDurationSeconds int `json:"maxDurationSeconds,omitempty"`
}

// UpdatesInfo says whether the server takes update requests for its hosts.
type UpdatesInfo struct {
	Enabled bool `json:"enabled"`
}

func (s *Server) getInfo(w http.ResponseWriter, _ *http.Request, c Client) {
	info := Info{Name: "arsch", Version: s.meta.Version, SchedulerVersion: s.meta.SchedulerVersion,
		Time: s.Now().UTC().Truncate(time.Second), Client: c, Updates: UpdatesInfo{Enabled: s.updates != nil}}
	if s.overrides != nil || s.remote {
		info.Overrides = OverridesInfo{Enabled: true, Writable: s.writable, Store: s.store, MaxDurationSeconds: int(override.MaxDuration / time.Second)}
		if o := s.github; o != nil {
			info.Overrides.Repo, info.Overrides.Branch, info.Overrides.Path = o.Repo, o.Branch, o.Path
		}
	}
	reply(w, http.StatusOK, info)
}

func (s *Server) getOpenAPI(w http.ResponseWriter, _ *http.Request, _ Client) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(OpenAPI)
}

// HostList is the answer of GET /api/v1/hosts.
type HostList struct {
	Time  time.Time   `json:"time"`
	Hosts []view.Host `json:"hosts"`
}

// hostsOf returns the hosts, with their decision logs only when the request asks for them
// (?events=true): the logs are most of the data and rarely what a client wants. Lists that the
// API promises are never null, whatever a host reported.
func (s *Server) hostsOf(r *http.Request) (time.Time, []view.Host) {
	o := s.hosts.Overview()
	events := r.URL.Query().Get("events") == "true"
	if o.Hosts == nil {
		o.Hosts = []view.Host{}
	}
	for i := range o.Hosts {
		st := o.Hosts[i].State
		if st == nil {
			continue
		}
		c := *st // the report itself belongs to the registry
		if !events {
			c.Events = nil
		}
		if c.Classes == nil {
			c.Classes = []manager.ClassStatus{}
		}
		if c.Capacity.GPUs == nil {
			c.Capacity.GPUs = []string{}
		}
		o.Hosts[i].State = &c
	}
	return o.Time, o.Hosts
}

func (s *Server) getHosts(w http.ResponseWriter, r *http.Request, _ Client) {
	t, hosts := s.hostsOf(r)
	reply(w, http.StatusOK, HostList{Time: t.UTC().Truncate(time.Second), Hosts: hosts})
}

func (s *Server) getHost(w http.ResponseWriter, r *http.Request, _ Client) {
	_, hosts := s.hostsOf(r)
	for _, h := range hosts {
		if h.Name == r.PathValue("name") {
			reply(w, http.StatusOK, h)
			return
		}
	}
	fail(w, http.StatusNotFound, "not_found", "no host "+strconv.Quote(r.PathValue("name"))+" reports to this overview")
}

// UpdateRequest is the answer of POST /api/v1/hosts/{name}/update.
type UpdateRequest struct {
	Host string `json:"host"`
	// Target is the version the host is asked to update to: the overview's own build.
	Target string `json:"target"`
}

func (s *Server) postUpdate(w http.ResponseWriter, r *http.Request, c Client) {
	name := r.PathValue("name")
	if s.updates == nil {
		fail(w, http.StatusNotImplemented, "not_enabled", `this overview does not offer updates ("updates" in its view.json)`)
		return
	}
	switch err := s.updates.RequestUpdate(name); {
	case errors.Is(err, view.ErrUnknownHost):
		fail(w, http.StatusNotFound, "not_found", "no host "+strconv.Quote(name)+" reports to this overview")
	case err != nil:
		fail(w, http.StatusConflict, "no_update", err.Error())
	default:
		s.log.Info("update requested", "client", c.Name, "host", name, "target", s.meta.Version)
		reply(w, http.StatusAccepted, UpdateRequest{Host: name, Target: s.meta.Version})
	}
}

func (s *Server) getServices(w http.ResponseWriter, _ *http.Request, _ Client) {
	sv := s.hosts.Overview().Services
	if sv == nil {
		sv = &view.Services{Overview: view.ServiceVersion{Version: s.meta.Version}}
	}
	reply(w, http.StatusOK, sv)
}

// ServicesUpdateRequest is the answer of POST /api/v1/services/update.
type ServicesUpdateRequest struct {
	// Target is the newest version the updater found, which it will update to; empty when it
	// has not found one yet (it looks again when it takes the request).
	Target string `json:"target,omitempty"`
}

func (s *Server) postServicesUpdate(w http.ResponseWriter, _ *http.Request, c Client) {
	req, _ := s.updates.(view.ServicesRequester)
	if req == nil {
		fail(w, http.StatusNotImplemented, "not_enabled", `this overview does not offer updates ("updates" in its view.json)`)
		return
	}
	if err := req.RequestServicesUpdate(); err != nil {
		fail(w, http.StatusConflict, "no_updater", err.Error())
		return
	}
	var target string
	if sv := s.hosts.Overview().Services; sv != nil && sv.Updater != nil && sv.Updater.Available != nil {
		target = sv.Updater.Available.Version
	}
	s.log.Info("update of the overview's services requested", "client", c.Name, "target", target)
	reply(w, http.StatusAccepted, ServicesUpdateRequest{Target: target})
}

func (s *Server) getHistory(w http.ResponseWriter, r *http.Request, _ Client) {
	hs, ok := s.hosts.(view.HistorySource)
	if !ok {
		fail(w, http.StatusNotImplemented, "not_enabled", "this overview keeps no history")
		return
	}
	hours := 1
	if v := r.URL.Query().Get("hours"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > int(view.HistoryKeep/time.Hour) {
			fail(w, http.StatusBadRequest, "invalid", fmt.Sprintf("hours must be a number from 1 to %d", int(view.HistoryKeep/time.Hour)))
			return
		}
		hours = n
	}
	reply(w, http.StatusOK, hs.History(time.Duration(hours)*time.Hour))
}

func (s *Server) getJournal(w http.ResponseWriter, r *http.Request, _ Client) {
	js, ok := s.hosts.(view.JournalSource)
	if !ok {
		fail(w, http.StatusNotImplemented, "not_enabled", "this overview keeps no journal of the coordinator")
		return
	}
	var after int64
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			fail(w, http.StatusBadRequest, "invalid", "after must be a number from 0")
			return
		}
		after = n
	}
	reply(w, http.StatusOK, js.Journal(after))
}

// OverrideList is the answer of GET /api/v1/overrides: the overrides in force.
type OverrideList struct {
	// Time is the server's clock, to compare the ends of the overrides with.
	Time      time.Time           `json:"time"`
	Overrides []override.Override `json:"overrides"`
	// Invalid names entries of the file that are ignored because they are malformed.
	Invalid []string `json:"invalid,omitempty"`
}

// OverrideInput is the body of PUT /api/v1/overrides/{id}. The override ends at Until or after
// Duration (one of the two); By defaults to the name of the calling client.
type OverrideInput struct {
	Classes   []string   `json:"classes,omitempty"`
	Repos     []string   `json:"repos,omitempty"`
	Hosts     []string   `json:"hosts,omitempty"`
	Priority  *int       `json:"priority,omitempty"`
	Exclusive bool       `json:"exclusive,omitempty"`
	Pause     bool       `json:"pause,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
	Duration  string     `json:"duration,omitempty"`
	By        string     `json:"by,omitempty"`
	Why       string     `json:"why"`
}

var overrideID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// file reads the override file. It answers itself when that fails and returns ok false.
func (s *Server) file(ctx context.Context, w http.ResponseWriter) (f override.File, sha string, ok bool) {
	if s.overrides == nil {
		fail(w, http.StatusNotImplemented, "not_enabled", `this overview keeps no overrides ("api.overrides" or "coordinator" in its view.json)`)
		return f, "", false
	}
	raw, sha, err := s.overrides.Get(ctx)
	if err == nil {
		f, err = override.Parse(raw)
	}
	if err != nil {
		s.log.Warn("override file not read", "error", err)
		fail(w, http.StatusBadGateway, "upstream", "the override file could not be read from "+s.where()+": "+err.Error())
		return f, "", false
	}
	return f, sha, true
}

func (s *Server) getOverrides(w http.ResponseWriter, r *http.Request, _ Client) {
	f, _, ok := s.file(r.Context(), w)
	if !ok {
		return
	}
	now := s.Now()
	list := OverrideList{Time: now.UTC().Truncate(time.Second), Overrides: f.Active(now), Invalid: f.Invalid}
	if list.Overrides == nil {
		list.Overrides = []override.Override{}
	}
	reply(w, http.StatusOK, list)
}

func (s *Server) getOverride(w http.ResponseWriter, r *http.Request, _ Client) {
	f, _, ok := s.file(r.Context(), w)
	if !ok {
		return
	}
	for _, o := range f.Active(s.Now()) {
		if o.ID == r.PathValue("id") {
			reply(w, http.StatusOK, o)
			return
		}
	}
	fail(w, http.StatusNotFound, "not_found", "no override "+strconv.Quote(r.PathValue("id"))+" in force")
}

// canWrite answers itself when the server cannot change the override file.
func (s *Server) canWrite(w http.ResponseWriter) bool {
	switch {
	case s.overrides == nil:
		fail(w, http.StatusNotImplemented, "not_enabled", `this overview keeps no overrides ("api.overrides" or "coordinator" in its view.json)`)
	case !s.writable:
		fail(w, http.StatusNotImplemented, "not_enabled", `this overview has no GitHub token to change the override file ("api.overrides.tokenEnv" in its view.json)`)
	default:
		return true
	}
	return false
}

func (s *Server) putOverride(w http.ResponseWriter, r *http.Request, c Client) {
	if !s.canWrite(w) {
		return
	}
	id := r.PathValue("id")
	if !overrideID.MatchString(id) {
		fail(w, http.StatusUnprocessableEntity, "invalid", "the id must be 1 to 64 letters, digits, dots, dashes or underscores")
		return
	}
	var in OverrideInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the body is larger than %d bytes", maxBody))
			return
		}
		fail(w, http.StatusBadRequest, "invalid", "the body is not an override: "+err.Error())
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		fail(w, http.StatusBadRequest, "invalid", "the body must be one JSON object")
		return
	}
	now := s.Now()
	o := override.Override{ID: id, Classes: in.Classes, Repos: in.Repos, Hosts: in.Hosts, Priority: in.Priority,
		Exclusive: in.Exclusive, Pause: in.Pause, By: strings.TrimSpace(in.By), Why: in.Why}
	if o.By == "" {
		o.By = c.Name
	}
	switch {
	case in.Until != nil && in.Duration != "":
		fail(w, http.StatusUnprocessableEntity, "invalid", "give until or duration, not both")
		return
	case in.Duration != "":
		d, err := time.ParseDuration(in.Duration)
		if err != nil || d <= 0 {
			fail(w, http.StatusUnprocessableEntity, "invalid", `duration must be a positive time span like "90m" or "3h"`)
			return
		}
		o.Until = now.Add(d).UTC().Truncate(time.Second)
	case in.Until != nil:
		o.Until = *in.Until
		if !o.Until.After(now) {
			fail(w, http.StatusUnprocessableEntity, "invalid", "until is in the past")
			return
		}
	}
	if o.Priority != nil && *o.Priority < 0 {
		fail(w, http.StatusUnprocessableEntity, "invalid", "priority must not be negative")
		return
	}
	if err := o.Validate(now); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid", strings.ReplaceAll(err.Error(), "\n", "; "))
		return
	}

	s.change.Lock()
	defer s.change.Unlock()
	f, sha, ok := s.file(r.Context(), w)
	if !ok {
		return
	}
	replaced := slices.ContainsFunc(f.Active(now), func(x override.Override) bool { return x.ID == id })
	message := fmt.Sprintf("prio: set %s until %s\n\n%s (%s, API client %s)", o.ID, o.Until.Format(time.RFC3339), o.Why, o.By, c.Name)
	if !s.write(r.Context(), w, c, "set", id, f.Set(o, now), sha, message) {
		return
	}
	s.log.Info("override set", "client", c.Name, "id", id, "until", o.Until.Format(time.RFC3339), "by", o.By, "why", o.Why)
	status := http.StatusCreated
	if replaced {
		status = http.StatusOK
	}
	reply(w, status, o)
}

func (s *Server) deleteOverride(w http.ResponseWriter, r *http.Request, c Client) {
	if !s.canWrite(w) {
		return
	}
	id := r.PathValue("id")
	s.change.Lock()
	defer s.change.Unlock()
	f, sha, ok := s.file(r.Context(), w)
	if !ok {
		return
	}
	nf, found := f.Clear(id, s.Now())
	if !found {
		fail(w, http.StatusNotFound, "not_found", "no override "+strconv.Quote(id)+" in force")
		return
	}
	if !s.write(r.Context(), w, c, "clear", id, nf, sha, fmt.Sprintf("prio: clear %s\n\n(API client %s)", id, c.Name)) {
		return
	}
	s.log.Info("override cleared", "client", c.Name, "id", id)
	w.WriteHeader(http.StatusNoContent)
}

// where names the place of the override file in errors.
func (s *Server) where() string {
	if s.store == "coordinator" {
		return "the coordinator's store"
	}
	return "GitHub"
}

// write stores the override file; it answers itself when that fails and returns false.
func (s *Server) write(ctx context.Context, w http.ResponseWriter, c Client, what, id string, f override.File, sha, message string) bool {
	err := s.overrides.Put(ctx, f.Marshal(), sha, message)
	switch {
	case err == nil:
		return true
	case errors.Is(err, override.ErrConflict):
		fail(w, http.StatusConflict, "conflict", override.ErrConflict.Error())
	default:
		fail(w, http.StatusBadGateway, "upstream", "the override file could not be written to "+s.where()+": "+err.Error())
	}
	s.log.Warn("override change failed", "client", c.Name, "change", what, "id", id, "error", err)
	return false
}

// rateLimit allows each key per requests in a fixed window.
type rateLimit struct {
	per    int
	window time.Duration
	now    func() time.Time
	mu     sync.Mutex
	seen   map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

// allow counts one request of key; false with the time until the next window when it is over.
func (l *rateLimit) allow(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if l.seen == nil {
		l.seen = map[string]*rateWindow{}
	}
	w := l.seen[key]
	if w == nil || now.Sub(w.start) >= l.window {
		w = &rateWindow{start: now}
		l.seen[key] = w
	}
	if w.n >= l.per {
		return w.start.Add(l.window).Sub(now), false
	}
	w.n++
	return 0, true
}
