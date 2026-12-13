package api

import (
	"github.com/coolcow/actions-runner-scheduler/internal/dispatch"

	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/manager"
	"github.com/coolcow/actions-runner-scheduler/internal/override"
	"github.com/coolcow/actions-runner-scheduler/internal/update"
	"github.com/coolcow/actions-runner-scheduler/internal/view"
)

const secret = "secret"

var (
	clock      = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	readToken  = view.APIToken(secret, "laptop", view.APIRead)
	writeToken = view.APIToken(secret, "ci", view.APIWrite)
)

// fakeGitHub keeps one override file like the contents API of GitHub: a write must name the
// version it replaces.
type fakeGitHub struct {
	mu      sync.Mutex
	content []byte // nil: no file yet
	version int
	puts    []string // commit messages
	token   string   // the token of the last request
	// conflict answers the next write with 409, down answers everything with 500, noRepo hides
	// the repository.
	conflict, down, noRepo bool
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	const file = "/repos/o/r/contents/priority.json"
	switch {
	case g.down:
		w.WriteHeader(http.StatusInternalServerError)
	case g.noRepo:
		w.WriteHeader(http.StatusNotFound)
	case r.URL.Path == "/repos/o/r", r.URL.Path == "/repos/o/r/git/ref/heads/priority":
		_, _ = w.Write([]byte(`{}`))
	case r.URL.Path == file && r.Method == http.MethodGet && g.content == nil:
		w.WriteHeader(http.StatusNotFound)
	case r.URL.Path == file && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]string{
			"content": base64.StdEncoding.EncodeToString(g.content), "sha": fmt.Sprint("v", g.version)})
	case r.URL.Path == file && r.Method == http.MethodPut:
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		want := ""
		if g.content != nil {
			want = fmt.Sprint("v", g.version)
		}
		if g.conflict || b["sha"] != want || b["branch"] != "priority" {
			g.conflict = false
			w.WriteHeader(http.StatusConflict)
			return
		}
		g.content, _ = base64.StdEncoding.DecodeString(b["content"])
		g.version++
		g.puts = append(g.puts, b["message"])
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// file returns the override file as GitHub has it.
func (g *fakeGitHub) file(t *testing.T) override.File {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	f, err := override.Parse(g.content)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// fakeHosts is an overview with fixed hosts that records what it is asked.
type fakeHosts struct {
	mu      sync.Mutex
	hosts   []view.Host
	windows []time.Duration
	asked   []string
	// services are the overview's own services; servicesAsked counts their update requests.
	services      *view.Services
	servicesAsked int
}

func (f *fakeHosts) Overview() view.Overview {
	f.mu.Lock()
	defer f.mu.Unlock()
	return view.Overview{Time: clock, Hosts: append([]view.Host(nil), f.hosts...), Services: f.services}
}

func (f *fakeHosts) RequestServicesUpdate() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.services == nil || f.services.Updater == nil {
		return view.ErrNoUpdater
	}
	f.servicesAsked++
	return nil
}

func (f *fakeHosts) Journal(after int64) dispatch.Journal {
	all := []dispatch.Entry{
		{Seq: 1, Time: clock, Kind: dispatch.EntrySeen, Class: "ci", Repo: "https://github.com/example-org/app", Request: 7, Job: "lint", QueuedAt: clock},
		{Seq: 2, Time: clock, Kind: dispatch.EntryAssigned, Class: "ci", Repo: "https://github.com/example-org/app", Request: 7, Job: "lint",
			QueuedAt: clock, Node: "build-1", Reason: "build-1 starts it at once (priority 5)"},
	}
	var out []dispatch.Entry
	for _, e := range all {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return dispatch.Journal{Epoch: "e1", Entries: out}
}

func (f *fakeHosts) History(window time.Duration) view.History {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.windows = append(f.windows, window)
	return view.History{Step: 60, Hosts: map[string][]view.Sample{
		"build-1": {{Time: clock.Add(-time.Minute).Unix(), CPU: 2.5, CPUReserved: 4, CPUBudget: 6, MemoryMB: 3000,
			MemoryReservedMB: 6144, MemoryBudgetMB: 9800, Running: 2, Waiting: 1}}}}
}

func (f *fakeHosts) RequestUpdate(host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hosts {
		if h.Name != host {
			continue
		}
		if h.State == nil || h.State.Update == nil {
			return view.ErrNoUpdate
		}
		f.asked = append(f.asked, host)
		return nil
	}
	return view.ErrUnknownHost
}

type env struct {
	t     *testing.T
	srv   *Server
	gh    *fakeGitHub
	hosts *fakeHosts
	logs  *bytes.Buffer
	now   time.Time
}

type option func(*options)

type options struct {
	githubToken string
	updates     bool
	history     bool
}

func withoutGitHubToken(o *options) { o.githubToken = "" }
func withoutUpdates(o *options)     { o.updates = false }
func withoutHistory(o *options)     { o.history = false }

// setup is an API over fixed hosts whose override file lives at a fake GitHub.
func setup(t *testing.T, apiJSON string, opts ...option) *env {
	t.Helper()
	o := options{githubToken: "gh-token", updates: true, history: true}
	for _, f := range opts {
		f(&o)
	}
	cfg, err := view.Parse([]byte(`{"api":` + apiJSON + `}`))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, gh: &fakeGitHub{}, hosts: &fakeHosts{hosts: fixtureHosts()}, logs: &bytes.Buffer{}, now: clock}
	github := httptest.NewServer(e.gh)
	t.Cleanup(github.Close)
	var src view.Source = e.hosts
	if !o.history {
		src = struct{ view.Source }{e.hosts}
	}
	var updates view.Requester
	if o.updates {
		updates = e.hosts
	}
	e.srv = New(cfg, secret, src, updates, o.githubToken, view.Meta{Version: "v1.2.0", SchedulerVersion: "abc1234"},
		slog.New(slog.NewTextHandler(e.logs, nil)))
	e.srv.SetOverridesAPI(github.URL)
	e.srv.Now = func() time.Time { return e.now }
	return e
}

const withOverrides = `{"overrides":{"repo":"o/r","tokenEnv":"X"}}`

type answer struct {
	code   int
	header http.Header
	body   string
}

// errorCode is the code of an error answer, "" for anything else.
func (a answer) errorCode() string {
	var e Error
	if json.Unmarshal([]byte(a.body), &e) != nil {
		return ""
	}
	return e.Error.Code
}

// decode reads an answer into a fresh T; a field T does not know fails the test.
func decode[T any](t *testing.T, a answer) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(strings.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("answer %d is not the expected JSON: %v\n%s", a.code, err, a.body)
	}
	return v
}

// do sends one request. Every answer must be what the OpenAPI document promises for it.
func (e *env) do(method, path, token, body string, header ...string) answer {
	e.t.Helper()
	var rd *strings.Reader
	req := httptest.NewRequest(method, path, nil)
	if body != "" {
		rd = strings.NewReader(body)
		req = httptest.NewRequest(method, path, rd)
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	a := answer{code: rec.Code, header: rec.Header(), body: rec.Body.String()}
	metrics := a.code == http.StatusOK && strings.HasSuffix(strings.SplitN(path, "?", 2)[0], "/metrics")
	if metrics && a.header.Get("Content-Type") != MetricsContentType {
		e.t.Errorf("%s %s: answer %d is not the Prometheus text format (%s)", method, path, a.code, a.header.Get("Content-Type"))
	}
	if a.body != "" && !metrics && !strings.HasPrefix(a.header.Get("Content-Type"), "application/json") {
		e.t.Errorf("%s %s: answer %d is no JSON (%s)", method, path, a.code, a.header.Get("Content-Type"))
	}
	if a.code >= 400 && method != http.MethodHead {
		if a.errorCode() == "" {
			e.t.Errorf("%s %s: answer %d has no error body: %s", method, path, a.code, a.body)
		}
		checkErrorCode(e.t, a.errorCode())
	}
	if got := a.header.Get("Cache-Control"); got != "no-store" && !strings.HasSuffix(path, "/openapi.json") {
		e.t.Errorf("%s %s: Cache-Control %q, want no-store", method, path, got)
	}
	checkDocumented(e.t, method, path, a.code)
	return a
}

func (e *env) get(path, token string) answer { return e.do(http.MethodGet, path, token, "") }

func TestEveryOperationNeedsAToken(t *testing.T) {
	e := setup(t, `{"overrides":{"repo":"o/r","tokenEnv":"X"},"revoked":["old"]}`)
	bad := map[string]string{
		"none":            "",
		"wrong":           "laptop.0000",
		"other secret":    view.APIToken("other", "laptop", view.APIWrite),
		"report token":    view.HostToken(secret, "build-1"),
		"level as name":   "write." + strings.SplitN(writeToken, ".", 2)[1],
		"no client name":  strings.SplitN(writeToken, ".", 2)[1],
		"upper case name": strings.ToUpper(writeToken),
	}
	for _, r := range e.srv.Routes() {
		if r.Level == "" {
			continue
		}
		path := strings.NewReplacer("{name}", "build-1", "{id}", "release").Replace(r.Path)
		for name, token := range bad {
			a := e.do(r.Method, path, token, "")
			if a.code != http.StatusUnauthorized || a.errorCode() != "unauthorized" ||
				a.header.Get("WWW-Authenticate") != `Bearer realm="api"` {
				t.Errorf("%s %s with token %q: %d %s", r.Method, r.Path, name, a.code, a.body)
			}
		}
		if a := e.do(r.Method, path, view.APIToken(secret, "old", view.APIWrite), ""); a.code != http.StatusForbidden || a.errorCode() != "token_revoked" {
			t.Errorf("%s %s with a revoked token: %d %s", r.Method, r.Path, a.code, a.body)
		}
	}
	if len(e.gh.puts) != 0 || len(e.hosts.asked) != 0 {
		t.Fatalf("a request without a valid token changed something: %v %v", e.gh.puts, e.hosts.asked)
	}
	// The message tells a missing token from a wrong one; the code is the same.
	if a := e.get("/api/v1", ""); !strings.Contains(a.body, "an API token is required") {
		t.Errorf("without a token: %s", a.body)
	}
	if a := e.get("/api/v1", "laptop.0000"); !strings.Contains(a.body, "not an API token of this overview") {
		t.Errorf("with a wrong token: %s", a.body)
	}
	// Basic authentication and a token in the URL are no way in.
	if a := e.do("GET", "/api/v1/hosts?token="+readToken, "", "", "Authorization", "Basic "+readToken); a.code != http.StatusUnauthorized {
		t.Fatalf("token outside the Bearer header accepted: %d", a.code)
	}
}

func TestWriteOperationsNeedLevelWrite(t *testing.T) {
	e := setup(t, withOverrides)
	writes := 0
	for _, r := range e.srv.Routes() {
		path := strings.NewReplacer("{name}", "build-1", "{id}", "release").Replace(r.Path)
		switch r.Level {
		case view.APIWrite:
			writes++
			if r.Method == http.MethodGet {
				t.Errorf("%s %s needs level write: a GET must not change anything", r.Method, r.Path)
			}
			a := e.do(r.Method, path, readToken, `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`)
			if a.code != http.StatusForbidden || a.errorCode() != "read_only" || !strings.Contains(a.body, "laptop") {
				t.Errorf("%s %s with a read token: %d %s", r.Method, r.Path, a.code, a.body)
			}
		case view.APIRead:
			if r.Method != http.MethodGet {
				t.Errorf("%s %s needs only level read: everything but GET changes something", r.Method, r.Path)
			}
		}
	}
	if writes != 4 {
		t.Fatalf("%d operations need level write, want 4 (set and clear an override, update a host, update the overview's services)", writes)
	}
	if len(e.gh.puts) != 0 || len(e.hosts.asked) != 0 {
		t.Fatalf("a read token changed something: %v %v", e.gh.puts, e.hosts.asked)
	}
}

func TestOpenAPIIsServedWithoutAToken(t *testing.T) {
	e := setup(t, `{}`)
	a := e.get("/api/v1/openapi.json", "")
	if a.code != http.StatusOK || a.body != string(OpenAPI) {
		t.Fatalf("%d, %d bytes", a.code, len(a.body))
	}
}

func TestUnknownPathsAndMethodsAnswerInJSON(t *testing.T) {
	e := setup(t, withOverrides)
	for _, path := range []string{"/api/v1/nope", "/api/v1/", "/api/v1/hosts/build-1/update/now", "/api/v1/overrides/a/b"} {
		if a := e.get(path, readToken); a.code != http.StatusNotFound || a.errorCode() != "not_found" {
			t.Errorf("GET %s: %d %s", path, a.code, a.body)
		}
	}
	a := e.do("PATCH", "/api/v1/overrides/release", writeToken, `{}`)
	if a.code != http.StatusMethodNotAllowed || a.errorCode() != "method_not_allowed" || a.header.Get("Allow") != "DELETE, GET, HEAD, PUT" {
		t.Fatalf("PATCH: %d %q %s", a.code, a.header.Get("Allow"), a.body)
	}
	if a := e.do("GET", "/api/v1/hosts/build-1/update", writeToken, ""); a.code != http.StatusMethodNotAllowed || a.header.Get("Allow") != "POST" {
		t.Fatalf("GET on the update request: %d %q", a.code, a.header.Get("Allow"))
	}
	// HEAD is GET without the body.
	if a := e.do("HEAD", "/api/v1/hosts", readToken, ""); a.code != http.StatusOK {
		t.Fatalf("HEAD: %d", a.code)
	}
	if a := e.do("HEAD", "/api/v1/hosts", "", ""); a.code != http.StatusUnauthorized {
		t.Fatalf("HEAD without a token: %d", a.code)
	}
}

// A page in a browser must not be able to use the API with a token it got hold of, or reach an
// overview on a private network through the visitor's browser.
func TestRequestsFromOtherWebPagesAreRefused(t *testing.T) {
	e := setup(t, withOverrides)
	a := e.do("GET", "/api/v1/hosts", readToken, "", "Origin", "https://evil.example")
	if a.code != http.StatusForbidden || a.errorCode() != "forbidden_origin" {
		t.Fatalf("foreign origin: %d %s", a.code, a.body)
	}
	if a := e.do("GET", "/api/v1/hosts", readToken, "", "Origin", "null"); a.code != http.StatusForbidden {
		t.Fatalf("opaque origin: %d", a.code)
	}
	if a := e.do("GET", "/api/v1/hosts", readToken, "", "Origin", "http://example.com"); a.code != http.StatusOK {
		t.Fatalf("the overview's own origin: %d %s", a.code, a.body) // httptest requests go to example.com
	}
	for _, h := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Headers"} {
		if a.header.Get(h) != "" {
			t.Fatalf("the API answers with %s", h)
		}
	}
	if a.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("answers must not be sniffed")
	}
}

func TestEachClientHasItsOwnRequestRate(t *testing.T) {
	e := setup(t, `{"requestsPerMinute":3}`)
	for i := range 3 {
		if a := e.get("/api/v1", readToken); a.code != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, a.code)
		}
	}
	a := e.get("/api/v1", readToken)
	if a.code != http.StatusTooManyRequests || a.errorCode() != "rate_limited" || a.header.Get("Retry-After") != "61" {
		t.Fatalf("fourth request: %d retry after %q %s", a.code, a.header.Get("Retry-After"), a.body)
	}
	if a := e.get("/api/v1", writeToken); a.code != http.StatusOK {
		t.Fatalf("another client is held back too: %d", a.code)
	}
	// A wrong token is refused before it counts for anyone.
	for range 5 {
		e.get("/api/v1", "laptop.0000")
	}
	e.now = e.now.Add(61 * time.Second)
	if a := e.get("/api/v1", readToken); a.code != http.StatusOK {
		t.Fatalf("after a minute: %d", a.code)
	}
}

func TestInfoNamesTheCallerAndTheFeatures(t *testing.T) {
	e := setup(t, withOverrides)
	info := decode[Info](t, e.get("/api/v1", writeToken))
	if !info.Time.Equal(clock) {
		t.Fatalf("time %s", info.Time)
	}
	info.Time = time.Time{}
	want := Info{Name: "actions-runner-scheduler", Version: "v1.2.0", SchedulerVersion: "abc1234",
		Client:    Client{Name: "ci", Level: "write"},
		Overrides: OverridesInfo{Enabled: true, Writable: true, Repo: "o/r", Branch: "priority", Path: "priority.json", MaxDurationSeconds: 7 * 24 * 3600},
		Updates:   UpdatesInfo{Enabled: true}}
	if info != want {
		t.Fatalf("info\n got %+v\nwant %+v", info, want)
	}

	e = setup(t, `{}`, withoutUpdates)
	info = decode[Info](t, e.get("/api/v1", readToken))
	if info.Client != (Client{Name: "laptop", Level: "read"}) || info.Overrides != (OverridesInfo{}) || info.Updates.Enabled {
		t.Fatalf("an overview without overrides and updates: %+v", info)
	}
	e = setup(t, withOverrides, withoutGitHubToken)
	info = decode[Info](t, e.get("/api/v1", readToken))
	if !info.Overrides.Enabled || info.Overrides.Writable {
		t.Fatalf("an overview without a GitHub token: %+v", info.Overrides)
	}
}

func TestHostsComeWithoutTheirLogsUnlessAsked(t *testing.T) {
	e := setup(t, `{}`)
	a := e.get("/api/v1/hosts", readToken)
	list := decode[HostList](t, a)
	if len(list.Hosts) != 3 || list.Hosts[0].Name != "build-1" || !list.Time.Equal(clock) {
		t.Fatalf("hosts: %s", a.body)
	}
	for _, h := range list.Hosts {
		if h.State != nil && h.State.Events != nil {
			t.Fatalf("%s comes with its log", h.Name)
		}
	}
	// Lists the API promises are lists, not null, whatever the host reported.
	if strings.Contains(a.body, "null") {
		t.Fatalf("the answer has a null: %s", a.body)
	}
	list = decode[HostList](t, e.get("/api/v1/hosts?events=true", readToken))
	if n := len(list.Hosts[0].State.Events); n != 3 {
		t.Fatalf("with events=true build-1 has %d events, want 3", n)
	}
	// The hosts of the overview itself keep their logs: the API works on copies.
	if len(e.hosts.hosts[0].State.Events) != 3 {
		t.Fatal("the API changed the overview's own data")
	}

	h := decode[view.Host](t, e.get("/api/v1/hosts/gpu-1", readToken))
	if h.Name != "gpu-1" || h.Status != view.HostLost || h.State.Classes[0].Offline == nil {
		t.Fatalf("one host: %+v", h)
	}
	h = decode[view.Host](t, e.get("/api/v1/hosts/build-1?events=true", readToken))
	if len(h.State.Events) != 3 {
		t.Fatalf("one host with events: %d", len(h.State.Events))
	}
	if a := e.get("/api/v1/hosts/nope", readToken); a.code != http.StatusNotFound || a.errorCode() != "not_found" {
		t.Fatalf("unknown host: %d %s", a.code, a.body)
	}
}

// The API and the reports of the schedulers meet in the registry of the overview.
func TestHostsAreTheOnesThatReport(t *testing.T) {
	cfg, err := view.Parse([]byte(`{"api":{},"updates":true}`))
	if err != nil {
		t.Fatal(err)
	}
	reg := view.NewRegistry(cfg, secret)
	srv := New(cfg, secret, reg, reg, "", view.Meta{Version: "v1.2.0"}, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	call := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("GET", "/api/v1/hosts", readToken); strings.TrimSpace(rec.Body.String()) == "" || !strings.Contains(rec.Body.String(), `"hosts":[]`) {
		t.Fatalf("before the first report: %s", rec.Body)
	}
	report := func(st manager.State) {
		t.Helper()
		b, _ := json.Marshal(st)
		req := httptest.NewRequest("POST", "/api/report", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+view.HostToken(secret, st.Host))
		rec := httptest.NewRecorder()
		reg.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("report of %s: %d %s", st.Host, rec.Code, rec.Body)
		}
	}
	for _, h := range fixtureHosts()[:2] {
		report(*h.State)
	}
	var list HostList
	if err := json.Unmarshal(call("GET", "/api/v1/hosts", readToken).Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Hosts) != 2 || list.Hosts[0].Name != "build-1" || list.Hosts[0].Status != view.HostOK || list.Hosts[1].Name != "gpu-1" {
		t.Fatalf("hosts: %+v", list.Hosts)
	}
	// A report token is not an API token, and an API token cannot report.
	if rec := call("GET", "/api/v1/hosts", view.HostToken(secret, "build-1")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("report token at the API: %d", rec.Code)
	}
	req := httptest.NewRequest("POST", "/api/report", strings.NewReader(`{"host":"ci"}`))
	req.Header.Set("Authorization", "Bearer "+writeToken)
	rec := httptest.NewRecorder()
	reg.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("API token at the report endpoint: %d", rec.Code)
	}
	// An update request reaches the host with the answer to its next report.
	if rec := call("POST", "/api/v1/hosts/build-1/update", writeToken); rec.Code != http.StatusAccepted {
		t.Fatalf("update request: %d %s", rec.Code, rec.Body)
	}
	var asked view.Host
	if err := json.Unmarshal(call("GET", "/api/v1/hosts/build-1", readToken).Body.Bytes(), &asked); err != nil || !asked.UpdateRequested {
		t.Fatalf("the request does not show: %v %+v", err, asked)
	}
}

func TestJournalAfterASequenceNumber(t *testing.T) {
	e := setup(t, `{}`)
	if j := decode[dispatch.Journal](t, e.get("/api/v1/journal", readToken)); j.Epoch != "e1" || len(j.Entries) != 2 || j.Entries[1].Node != "build-1" {
		t.Fatalf("journal: %+v", j)
	}
	if j := decode[dispatch.Journal](t, e.get("/api/v1/journal?after=1", readToken)); len(j.Entries) != 1 || j.Entries[0].Seq != 2 {
		t.Fatalf("after 1: %+v", j)
	}
	for _, bad := range []string{"-1", "x"} {
		if a := e.get("/api/v1/journal?after="+bad, readToken); a.code != http.StatusBadRequest || a.errorCode() != "invalid" {
			t.Errorf("after=%s: %d %s", bad, a.code, a.body)
		}
	}
	e = setup(t, `{}`, withoutHistory)
	if a := e.get("/api/v1/journal", readToken); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" {
		t.Fatalf("an overview without journal: %d %s", a.code, a.body)
	}
}

func TestHistoryTakesOneToTwentyFourHours(t *testing.T) {
	e := setup(t, `{}`)
	h := decode[view.History](t, e.get("/api/v1/history", readToken))
	if h.Step != 60 || len(h.Hosts["build-1"]) != 1 || h.Hosts["build-1"][0].CPUBudget != 6 {
		t.Fatalf("history: %+v", h)
	}
	e.get("/api/v1/history?hours=24", readToken)
	if got := e.hosts.windows; len(got) != 2 || got[0] != time.Hour || got[1] != 24*time.Hour {
		t.Fatalf("windows asked for: %v", got)
	}
	for _, bad := range []string{"0", "25", "-1", "x", "1.5"} {
		if a := e.get("/api/v1/history?hours="+bad, readToken); a.code != http.StatusBadRequest || a.errorCode() != "invalid" {
			t.Errorf("hours=%s: %d %s", bad, a.code, a.body)
		}
	}
	e = setup(t, `{}`, withoutHistory)
	if a := e.get("/api/v1/history", readToken); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" {
		t.Fatalf("an overview without history: %d %s", a.code, a.body)
	}
}

func TestOverridesSetListGetClear(t *testing.T) {
	e := setup(t, withOverrides)
	a := e.get("/api/v1/overrides", readToken)
	if list := decode[OverrideList](t, a); len(list.Overrides) != 0 || !strings.Contains(a.body, `"overrides":[]`) {
		t.Fatalf("no file yet: %s", a.body)
	}

	a = e.do("PUT", "/api/v1/overrides/release", writeToken,
		`{"classes":["release-build"],"priority":1,"exclusive":true,"duration":"3h","why":"release 2.4 goes out today"}`)
	if a.code != http.StatusCreated {
		t.Fatalf("set: %d %s", a.code, a.body)
	}
	o := decode[override.Override](t, a)
	if o.ID != "release" || !o.Until.Equal(clock.Add(3*time.Hour)) || o.By != "ci" || *o.Priority != 1 || !o.Exclusive {
		t.Fatalf("set answers %+v", o)
	}
	if got := e.gh.puts; len(got) != 1 || got[0] != "prio: set release until 2026-11-09T15:00:00Z\n\nrelease 2.4 goes out today (ci, API client ci)" {
		t.Fatalf("commit: %q", got)
	}
	if e.gh.token != "gh-token" {
		t.Fatalf("GitHub was asked with token %q", e.gh.token)
	}
	if !strings.Contains(e.logs.String(), "override set") || !strings.Contains(e.logs.String(), "client=ci") {
		t.Fatalf("the change is not logged with its client: %s", e.logs)
	}

	if list := decode[OverrideList](t, e.get("/api/v1/overrides", readToken)); len(list.Overrides) != 1 || list.Overrides[0].ID != "release" {
		t.Fatalf("list: %+v", list)
	}
	if o := decode[override.Override](t, e.get("/api/v1/overrides/release", readToken)); o.Why != "release 2.4 goes out today" {
		t.Fatalf("get: %+v", o)
	}

	// The same id again replaces the override; `until` and `by` can be given.
	a = e.do("PUT", "/api/v1/overrides/release", writeToken,
		`{"repos":["example-org/app"],"hosts":["build-1"],"pause":true,"until":"2026-11-10T08:00:00+01:00","by":"release manager","why":"moved"}`)
	if a.code != http.StatusOK {
		t.Fatalf("replace: %d %s", a.code, a.body)
	}
	o = decode[override.Override](t, a)
	if o.By != "release manager" || !o.Until.Equal(time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)) || o.Priority != nil || !o.Pause {
		t.Fatalf("replace answers %+v", o)
	}
	if f := e.gh.file(t); len(f.Overrides) != 1 || f.Overrides[0].Repos[0] != "example-org/app" {
		t.Fatalf("file: %+v", f)
	}
	if got := e.gh.puts[1]; !strings.HasSuffix(got, "moved (release manager, API client ci)") {
		t.Fatalf("commit: %q", got)
	}

	// A second override, then the first one ends.
	if a := e.do("PUT", "/api/v1/overrides/docs.later", writeToken, `{"classes":["docs"],"priority":9,"duration":"30m","why":"w"}`); a.code != http.StatusCreated {
		t.Fatalf("second override: %d %s", a.code, a.body)
	}
	if a := e.do("DELETE", "/api/v1/overrides/release", writeToken, ""); a.code != http.StatusNoContent || a.body != "" {
		t.Fatalf("clear: %d %s", a.code, a.body)
	}
	if got := e.gh.puts[3]; got != "prio: clear release\n\n(API client ci)" {
		t.Fatalf("commit: %q", got)
	}
	if a := e.get("/api/v1/overrides/release", readToken); a.code != http.StatusNotFound || a.errorCode() != "not_found" {
		t.Fatalf("get after clear: %d %s", a.code, a.body)
	}
	if a := e.do("DELETE", "/api/v1/overrides/release", writeToken, ""); a.code != http.StatusNotFound {
		t.Fatalf("clear twice: %d", a.code)
	}
	if f := e.gh.file(t); len(f.Overrides) != 1 || f.Overrides[0].ID != "docs.later" {
		t.Fatalf("file: %+v", f)
	}

	// An override ends by itself: it is no longer listed, and the next change drops it from the file.
	e.now = e.now.Add(31 * time.Minute)
	if list := decode[OverrideList](t, e.get("/api/v1/overrides", readToken)); len(list.Overrides) != 0 {
		t.Fatalf("an ended override is listed: %+v", list)
	}
	if a := e.do("DELETE", "/api/v1/overrides/docs.later", writeToken, ""); a.code != http.StatusNotFound {
		t.Fatalf("clear an ended override: %d", a.code)
	}
}

func TestOverrideRules(t *testing.T) {
	e := setup(t, withOverrides)
	big := `{"classes":["a"],"pause":true,"duration":"1h","why":"` + strings.Repeat("x", maxBody) + `"}`
	cases := []struct {
		name, id, body string
		code           int
		says           string
	}{
		{"no JSON", "x", `classes=a`, 400, "not an override"},
		{"empty body", "x", ``, 400, "not an override"},
		{"unknown field", "x", `{"classes":["a"],"prio":1,"duration":"1h","why":"w"}`, 400, `unknown field \"prio\"`},
		{"the id in the body", "x", `{"id":"y","classes":["a"],"pause":true,"duration":"1h","why":"w"}`, 400, "unknown field"},
		{"wrong type", "x", `{"classes":"a","pause":true,"duration":"1h","why":"w"}`, 400, "not an override"},
		{"two objects", "x", `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}{}`, 400, "one JSON object"},
		{"too large", "x", big, 413, "larger than"},
		{"no selector", "x", `{"pause":true,"duration":"1h","why":"w"}`, 422, "classes, repos or hosts are required"},
		{"no effect", "x", `{"classes":["a"],"duration":"1h","why":"w"}`, 422, "priority, exclusive or pause is required"},
		{"no end", "x", `{"classes":["a"],"pause":true,"why":"w"}`, 422, "until is required"},
		{"two ends", "x", `{"classes":["a"],"pause":true,"duration":"1h","until":"2026-11-09T13:00:00Z","why":"w"}`, 422, "not both"},
		{"end in the past", "x", `{"classes":["a"],"pause":true,"until":"2026-11-09T11:00:00Z","why":"w"}`, 422, "in the past"},
		{"more than a week", "x", `{"classes":["a"],"pause":true,"duration":"169h","why":"w"}`, 422, "more than"},
		{"no duration", "x", `{"classes":["a"],"pause":true,"duration":"soon","why":"w"}`, 422, "duration must be"},
		{"negative duration", "x", `{"classes":["a"],"pause":true,"duration":"-1h","why":"w"}`, 422, "duration must be"},
		{"negative priority", "x", `{"classes":["a"],"priority":-1,"duration":"1h","why":"w"}`, 422, "must not be negative"},
		{"no reason", "x", `{"classes":["a"],"pause":true,"duration":"1h","why":" "}`, 422, "by and why are required"},
		{"repository without owner", "x", `{"repos":["app"],"pause":true,"duration":"1h","why":"w"}`, 422, "owner/repo"},
		{"id with a space", "a%20b", `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`, 422, "the id must be"},
		{"id that begins with a dot", ".x", `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`, 422, "the id must be"},
		{"long id", strings.Repeat("a", 65), `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`, 422, "the id must be"},
	}
	for _, c := range cases {
		a := e.do("PUT", "/api/v1/overrides/"+c.id, writeToken, c.body)
		code := "invalid"
		if c.code == http.StatusRequestEntityTooLarge {
			code = "too_large"
		}
		if a.code != c.code || a.errorCode() != code || !strings.Contains(a.body, c.says) {
			t.Errorf("%s: %d %s, want %d with %q", c.name, a.code, a.body, c.code, c.says)
		}
	}
	// An override that breaks several rules names them all in one line.
	a := e.do("PUT", "/api/v1/overrides/x", writeToken, `{"duration":"1h","why":"w"}`)
	if !strings.Contains(a.body, "classes, repos or hosts are required; priority, exclusive or pause is required") {
		t.Errorf("several rules: %s", a.body)
	}
	if len(e.gh.puts) != 0 {
		t.Fatalf("an invalid override was written: %q", e.gh.puts)
	}
	// The limits themselves are fine: 64 characters, exactly a week.
	if a := e.do("PUT", "/api/v1/overrides/"+strings.Repeat("a", 64), writeToken, `{"hosts":["build-1"],"pause":true,"duration":"168h","why":"w"}`); a.code != http.StatusCreated {
		t.Fatalf("an override at the limits: %d %s", a.code, a.body)
	}
}

func TestOverridesNeedAFileAndChangesAGitHubToken(t *testing.T) {
	e := setup(t, `{}`)
	body := `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`
	for _, r := range [][2]string{{"GET", "/api/v1/overrides"}, {"GET", "/api/v1/overrides/x"}, {"PUT", "/api/v1/overrides/x"}, {"DELETE", "/api/v1/overrides/x"}} {
		if a := e.do(r[0], r[1], writeToken, body); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" || !strings.Contains(a.body, "api.overrides") {
			t.Errorf("%s %s without an override file: %d %s", r[0], r[1], a.code, a.body)
		}
	}

	e = setup(t, withOverrides, withoutGitHubToken)
	e.gh.content = []byte(`{"overrides":[{"id":"release","classes":["a"],"exclusive":true,"until":"2026-11-09T15:00:00Z","by":"me","why":"w"}]}`)
	list := decode[OverrideList](t, e.get("/api/v1/overrides", readToken))
	if len(list.Overrides) != 1 || e.gh.token != "" {
		t.Fatalf("reading without a GitHub token: %+v, token %q", list, e.gh.token)
	}
	for _, r := range [][2]string{{"PUT", "/api/v1/overrides/x"}, {"DELETE", "/api/v1/overrides/release"}} {
		if a := e.do(r[0], r[1], writeToken, body); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" || !strings.Contains(a.body, "tokenEnv") {
			t.Errorf("%s %s without a GitHub token: %d %s", r[0], r[1], a.code, a.body)
		}
	}
	if len(e.gh.puts) != 0 {
		t.Fatal("written without a token")
	}
}

func TestEndedAndInvalidEntriesOfTheFile(t *testing.T) {
	e := setup(t, withOverrides)
	e.gh.content = []byte(`{"overrides":[
 {"id":"ended","classes":["a"],"pause":true,"until":"2026-11-09T11:59:00Z","by":"me","why":"w"},
 {"id":"broken","classes":["a"],"until":"2026-11-09T15:00:00Z","by":"me","why":"w"},
 {"id":"release","classes":["a"],"exclusive":true,"until":"2026-11-09T15:00:00Z","by":"me","why":"w"}]}`)
	list := decode[OverrideList](t, e.get("/api/v1/overrides", readToken))
	if len(list.Overrides) != 1 || list.Overrides[0].ID != "release" {
		t.Fatalf("in force: %+v", list.Overrides)
	}
	if len(list.Invalid) != 1 || !strings.Contains(list.Invalid[0], "broken") || !strings.Contains(list.Invalid[0], "priority, exclusive or pause") {
		t.Fatalf("invalid: %q", list.Invalid)
	}
	if a := e.get("/api/v1/overrides/ended", readToken); a.code != http.StatusNotFound {
		t.Fatalf("an ended override: %d", a.code)
	}
}

func TestOverrideChangesFailCleanly(t *testing.T) {
	body := `{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`

	e := setup(t, withOverrides)
	e.gh.conflict = true
	a := e.do("PUT", "/api/v1/overrides/x", writeToken, body)
	if a.code != http.StatusConflict || a.errorCode() != "conflict" {
		t.Fatalf("a change at the same time: %d %s", a.code, a.body)
	}
	if !strings.Contains(e.logs.String(), "override change failed") {
		t.Fatalf("the failed change is not logged: %s", e.logs)
	}
	if a := e.do("PUT", "/api/v1/overrides/x", writeToken, body); a.code != http.StatusCreated {
		t.Fatalf("the same request again: %d %s", a.code, a.body)
	}

	e.gh.down = true
	for _, r := range [][2]string{{"GET", "/api/v1/overrides"}, {"GET", "/api/v1/overrides/x"}, {"PUT", "/api/v1/overrides/y"}, {"DELETE", "/api/v1/overrides/x"}} {
		if a := e.do(r[0], r[1], writeToken, body); a.code != http.StatusBadGateway || a.errorCode() != "upstream" {
			t.Errorf("%s %s while GitHub is down: %d %s", r[0], r[1], a.code, a.body)
		}
	}

	// A repository GitHub does not show is a fault, not "no overrides".
	e = setup(t, withOverrides)
	e.gh.noRepo = true
	a = e.get("/api/v1/overrides", readToken)
	if a.code != http.StatusBadGateway || !strings.Contains(a.body, "repository not found") {
		t.Fatalf("wrong repository: %d %s", a.code, a.body)
	}
	// The GitHub token never shows in an answer or in the log.
	if strings.Contains(a.body, "gh-token") || strings.Contains(e.logs.String(), "gh-token") {
		t.Fatal("the GitHub token leaks")
	}
}

func TestChangesAtTheSameTimeBothLand(t *testing.T) {
	e := setup(t, withOverrides)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("PUT", fmt.Sprintf("/api/v1/overrides/o%d", i),
				strings.NewReader(`{"classes":["a"],"pause":true,"duration":"1h","why":"w"}`))
			req.Header.Set("Authorization", "Bearer "+writeToken)
			rec := httptest.NewRecorder()
			e.srv.ServeHTTP(rec, req)
			codes[i] = rec.Code
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusCreated {
			t.Errorf("change %d: %d", i, c)
		}
	}
	if f := e.gh.file(t); len(f.Overrides) != len(codes) {
		t.Fatalf("the file has %d overrides, want %d", len(f.Overrides), len(codes))
	}
}

func TestUpdateRequests(t *testing.T) {
	e := setup(t, `{}`)
	a := e.do("POST", "/api/v1/hosts/build-1/update", writeToken, "")
	if a.code != http.StatusAccepted {
		t.Fatalf("update: %d %s", a.code, a.body)
	}
	if u := decode[UpdateRequest](t, a); u != (UpdateRequest{Host: "build-1", Target: "v1.2.0"}) || len(e.hosts.asked) != 1 {
		t.Fatalf("update answers %+v, asked %v", u, e.hosts.asked)
	}
	if !strings.Contains(e.logs.String(), "update requested") || !strings.Contains(e.logs.String(), "client=ci") {
		t.Fatalf("the request is not logged with its client: %s", e.logs)
	}
	if a := e.do("POST", "/api/v1/hosts/nope/update", writeToken, ""); a.code != http.StatusNotFound || a.errorCode() != "not_found" {
		t.Fatalf("unknown host: %d %s", a.code, a.body)
	}
	if a := e.do("POST", "/api/v1/hosts/gpu-1/update", writeToken, ""); a.code != http.StatusConflict || a.errorCode() != "no_update" {
		t.Fatalf("a host that does not update from the overview: %d %s", a.code, a.body)
	}
	e = setup(t, `{}`, withoutUpdates)
	if a := e.do("POST", "/api/v1/hosts/build-1/update", writeToken, ""); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" {
		t.Fatalf("an overview without updates: %d %s", a.code, a.body)
	}
}

func TestServicesAndTheirUpdate(t *testing.T) {
	e := setup(t, `{}`)
	// Without an updater: the overview's own build, and no update.
	a := e.get("/api/v1/services", readToken)
	if sv := decode[view.Services](t, a); a.code != http.StatusOK || sv.Overview.Version != "v1.2.0" || sv.Updater != nil {
		t.Fatalf("services: %d %s", a.code, a.body)
	}
	if a := e.do("POST", "/api/v1/services/update", writeToken, ""); a.code != http.StatusConflict || a.errorCode() != "no_updater" {
		t.Fatalf("update without an updater: %d %s", a.code, a.body)
	}
	e.hosts.services = &view.Services{Overview: view.ServiceVersion{Version: "v1.2.0"},
		Updater: &view.UpdaterState{StackReport: update.StackReport{Available: &update.Available{Version: "v1.3.0"}}}}
	a = e.do("POST", "/api/v1/services/update", writeToken, "")
	if u := decode[ServicesUpdateRequest](t, a); a.code != http.StatusAccepted || u.Target != "v1.3.0" || e.hosts.servicesAsked != 1 {
		t.Fatalf("update: %d %s", a.code, a.body)
	}
	if a := e.do("POST", "/api/v1/services/update", readToken, ""); a.code != http.StatusForbidden || e.hosts.servicesAsked != 1 {
		t.Fatalf("a read token: %d %s", a.code, a.body)
	}
	e = setup(t, `{}`, withoutUpdates)
	if a := e.do("POST", "/api/v1/services/update", writeToken, ""); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" {
		t.Fatalf("an overview without updates: %d %s", a.code, a.body)
	}
}

func TestTheAPINeedsItsSection(t *testing.T) {
	for _, bad := range []string{
		`{"api":{"overrides":{"repo":"norepo"}}}`,
		`{"api":{"overrides":{"repo":"o/r","branch":"a..b"}}}`,
		`{"api":{"overrides":{"repo":"o/r","path":"../x"}}}`,
		`{"api":{"overrides":{"repo":"o/r?x=1"}}}`,
		`{"api":{"unknown":1}}`,
		`{"mcp":{"priorityRepo":"o/r"}}`,
	} {
		if _, err := view.Parse([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	cfg, err := view.Parse([]byte(`{"api":{"overrides":{"repo":"o/r"}}}`))
	if err != nil || cfg.API.Overrides.Branch != "priority" || cfg.API.Overrides.Path != "priority.json" || cfg.API.RequestsPerMinute != 120 {
		t.Fatalf("defaults: %v %+v", err, cfg.API)
	}
}

// Tokens issued for the MCP endpoint that the overview had before the REST API stay valid: the
// derivation is pinned here with tokens computed outside this program.
func TestTokensOfTheFormerMCPEndpointStayValid(t *testing.T) {
	const (
		write = "laptop.fa4dffd0ae66155fc0f5eb972b824575c29934c2a9fa0e3e506fb8920b9ae0d1" // HMAC-SHA256("secret", "mcp-write:laptop")
		read  = "laptop.7c5f42d6d05c716317a600be861eb01d63f948201e773f7cbdfc8ed0d5f53fa4" // HMAC-SHA256("secret", "mcp-read:laptop")
	)
	if got := view.APIToken(secret, "laptop", view.APIWrite); got != write {
		t.Fatalf("write token %s", got)
	}
	if got := view.APIToken(secret, "laptop", view.APIRead); got != read {
		t.Fatalf("read token %s", got)
	}
	e := setup(t, `{}`)
	if c := decode[Info](t, e.get("/api/v1", write)).Client; c != (Client{Name: "laptop", Level: "write"}) {
		t.Fatalf("client of the write token: %+v", c)
	}
	if c := decode[Info](t, e.get("/api/v1", read)).Client; c != (Client{Name: "laptop", Level: "read"}) {
		t.Fatalf("client of the read token: %+v", c)
	}
}
