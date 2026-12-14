package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/api"
	"github.com/coolcow/arsch/internal/ghapp"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/view"
)

// serve builds the overview for a configuration and an environment.
func serve(t *testing.T, config string, demo bool, env map[string]string) (http.Handler, *bytes.Buffer) {
	t.Helper()
	cfg, err := view.Parse([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	if cfg.Central != nil && !demo {
		// The coordinator runs beside the overview, as in compose.view.yml.
		ch, err := centralService(context.Background(), cfg, func(k string) string { return env[k] }, log)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(ch)
		t.Cleanup(srv.Close)
		cfg.Central.URL = srv.URL
	}
	h, _, err := overview(cfg, demo, view.Meta{Version: "v1.2.0"}, func(k string) string { return env[k] }, log)
	if err != nil {
		t.Fatal(err)
	}
	return h, &logs
}

func request(h http.Handler, method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestOverviewServesThePageAndTheAPIBesideIt(t *testing.T) {
	env := map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret", "GH": "gh-token"}
	h, logs := serve(t, `{"updates":true,"api":{"overrides":{"repo":"o/r","tokenEnv":"GH"}}}`, false, env)
	token := view.APIToken("secret", "laptop", view.APIRead)

	if rec := request(h, "GET", "/", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("page: %d", rec.Code)
	}
	if rec := request(h, "GET", "/api/hosts", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"hosts":[]`) {
		t.Fatalf("the page's data: %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/api/v1", "/api/v1/hosts", "/api/v1/overrides"} {
		if rec := request(h, "GET", path, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a token: %d", path, rec.Code)
		}
	}
	rec := request(h, "GET", "/api/v1", token)
	var info api.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || rec.Code != 200 {
		t.Fatalf("info: %d %s", rec.Code, rec.Body)
	}
	if info.Version != "v1.2.0" || info.Client.Name != "laptop" || !info.Overrides.Writable || !info.Updates.Enabled {
		t.Fatalf("info: %+v", info)
	}
	if rec := request(h, "GET", "/api/v1/openapi.json", ""); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), api.OpenAPI) {
		t.Fatalf("openapi.json: %d", rec.Code)
	}
	if rec := request(h, "GET", "/api/v1/nope", token); rec.Code != 404 || !strings.Contains(rec.Body.String(), `"not_found"`) {
		t.Fatalf("unknown API path: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), "API at /api/v1") || strings.Contains(logs.String(), "gh-token") || strings.Contains(logs.String(), "secret") {
		t.Fatalf("log: %s", logs)
	}
}

func TestOverviewWithoutAPISectionServesNone(t *testing.T) {
	h, _ := serve(t, `{}`, false, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"})
	token := view.APIToken("secret", "laptop", view.APIWrite)
	for _, path := range []string{"/api/v1", "/api/v1/hosts", "/api/v1/openapi.json", "/mcp"} {
		if rec := request(h, "GET", path, token); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, rec.Code)
		}
	}
}

func TestAPIWithoutGitHubTokenOnlyReadsOverrides(t *testing.T) {
	h, logs := serve(t, `{"api":{"overrides":{"repo":"o/r","tokenEnv":"GH"}}}`, false, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"})
	rec := request(h, "GET", "/api/v1", view.APIToken("secret", "laptop", view.APIWrite))
	var info api.Info
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if !info.Overrides.Enabled || info.Overrides.Writable || info.Updates.Enabled {
		t.Fatalf("info: %+v", info)
	}
	if !strings.Contains(logs.String(), "cannot change overrides") {
		t.Fatalf("the missing token is not logged: %s", logs)
	}
}

// The demo shows made-up hosts and must not touch anything real. Its API works in full all the
// same, so that a client can be tried against it: the overrides live in memory.
func TestDemoIsASandbox(t *testing.T) {
	config := `{"updates":true,"api":{"overrides":{"repo":"o/r","tokenEnv":"GH"}}}`
	h, logs := serve(t, config, true, map[string]string{"GH": "gh-token"})
	if rec := request(h, "GET", "/api/v1", view.APIToken("", "laptop", view.APIRead)); rec.Code != http.StatusNotFound {
		t.Fatalf("the demo without a secret serves the API: %d", rec.Code)
	}
	if !strings.Contains(logs.String(), "the API is off") {
		t.Fatalf("log: %s", logs)
	}
	if rec := request(h, "POST", "/api/report", view.HostToken("", "build-1")); rec.Code == 200 {
		t.Fatal("the demo takes reports")
	}

	h, _ = serve(t, config, true, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret", "GH": "gh-token"})
	token := view.APIToken("secret", "laptop", view.APIWrite)
	rec := request(h, "GET", "/api/v1", token)
	var info api.Info
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	// Overrides can be changed, but in no repository; hosts cannot be asked to update.
	if rec.Code != 200 || !info.Overrides.Enabled || !info.Overrides.Writable || info.Overrides.Repo != "" || info.Updates.Enabled {
		t.Fatalf("the API of the demo: %d %+v", rec.Code, info)
	}
	if rec := request(h, "POST", "/api/v1/hosts/build-1/update", token); rec.Code != http.StatusNotImplemented {
		t.Fatalf("update request in the demo: %d", rec.Code)
	}

	// The made-up override is there until someone changes the overrides.
	overrides := func() []string {
		var list api.OverrideList
		if rec := request(h, "GET", "/api/v1/overrides", token); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
			t.Fatalf("overrides: %d %s", rec.Code, rec.Body)
		}
		var ids []string
		for _, o := range list.Overrides {
			ids = append(ids, o.ID)
		}
		return ids
	}
	if got := overrides(); !slices.Equal(got, []string{"api-later"}) {
		t.Fatalf("overrides of the demo: %v", got)
	}
	// A pause set through the API shows on the demo hosts, as it would on real ones.
	put := httptest.NewRequest("PUT", "/api/v1/overrides/free-build-2", strings.NewReader(`{"hosts":["build-2"],"pause":true,"duration":"1h","why":"try it"}`))
	put.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, put)
	if rec.Code != http.StatusCreated {
		t.Fatalf("set an override in the demo: %d %s", rec.Code, rec.Body)
	}
	var list api.HostList
	if err := json.Unmarshal(request(h, "GET", "/api/v1/hosts", token).Body.Bytes(), &list); err != nil || len(list.Hosts) != 3 {
		t.Fatalf("demo hosts: %v %d", err, len(list.Hosts))
	}
	for _, host := range list.Hosts {
		for _, c := range host.State.Classes {
			if c.Paused != (host.Name == "build-2") {
				t.Errorf("class %s on %s: paused %v", c.Name, host.Name, c.Paused)
			}
			if c.Name == "api-ci" && (c.Priority != 9 || c.ConfiguredPriority == nil || *c.ConfiguredPriority != 7) {
				t.Errorf("class api-ci on %s lost the override that was there: %+v", host.Name, c)
			}
		}
		if host.Name != "workstation" && len(host.State.Overrides) != 2 {
			t.Errorf("%s shows %d overrides", host.Name, len(host.State.Overrides))
		}
	}
	for _, id := range []string{"api-later", "free-build-2"} {
		if rec := request(h, "DELETE", "/api/v1/overrides/"+id, token); rec.Code != http.StatusNoContent {
			t.Fatalf("end %s in the demo: %d %s", id, rec.Code, rec.Body)
		}
	}
	// What was cleared stays cleared: the made-up override does not come back.
	if got := overrides(); len(got) != 0 {
		t.Fatalf("overrides after clearing them: %v", got)
	}
}

func TestOverviewNeedsItsSecret(t *testing.T) {
	cfg, _ := view.Parse([]byte(`{}`))
	if _, _, err := overview(cfg, false, view.Meta{}, func(string) string { return "" }, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil ||
		!strings.Contains(err.Error(), "RUNNER_SCHEDULER_REPORT_TOKEN") {
		t.Fatalf("an overview without its secret: %v", err)
	}
}

func TestPrintTokens(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "view.json")
	withAPI := filepath.Join(dir, "view-api.json")
	if err := os.WriteFile(plain, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(withAPI, []byte(`{"api":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", "secret")
	if err := printAPIToken(plain, "laptop", view.APIRead); err == nil || !strings.Contains(err.Error(), "no api section") {
		t.Fatalf("a token for an overview without API: %v", err)
	}
	for _, bad := range [][2]string{{"Laptop", view.APIRead}, {"", view.APIRead}, {"a.b", view.APIRead}, {"laptop", "root"}, {"laptop", ""}} {
		if err := printAPIToken(withAPI, bad[0], bad[1]); err == nil {
			t.Errorf("client %q level %q accepted", bad[0], bad[1])
		}
	}
	if err := printAPIToken(withAPI, "laptop", view.APIWrite); err != nil {
		t.Fatal(err)
	}
	if err := printToken(plain, "build-1"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", "")
	if err := printAPIToken(withAPI, "laptop", view.APIRead); err == nil {
		t.Fatal("a token without the secret")
	}
}

// With api.pageOverrides the page sets and ends overrides itself, behind the page's login: no
// token, but only from the page.
func TestPageSetsAndEndsOverrides(t *testing.T) {
	config := `{"api":{"overrides":{"repo":"o/r"},"pageOverrides":true}}`
	h, _ := serve(t, config, true, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"})
	send := func(method, path, body string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := request(h, "GET", "/api/hosts", ""); !strings.Contains(rec.Body.String(), `"overrides":true`) {
		t.Fatalf("the page does not offer its form: %s", rec.Body)
	}
	body := `{"classes":["docs"],"pause":true,"duration":"1h","by":"ana","why":"release"}`
	page := []string{"X-Requested-By", "overview", "Sec-Fetch-Site", "same-origin"}
	for name, header := range map[string][]string{
		"no header":  nil,
		"cross-site": {"X-Requested-By", "overview", "Sec-Fetch-Site", "cross-site"},
	} {
		if rec := send("PUT", "/api/overrides/release", body, header...); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := send("PUT", "/api/overrides/release", body, page...); rec.Code != http.StatusCreated {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	rec := send("GET", "/api/overrides", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"id":"release"`) || !strings.Contains(rec.Body.String(), `"by":"ana"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := send("PUT", "/api/overrides/bad", `{"duration":"1h","why":"x","priority":-1}`, page...); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("the API's rules do not hold: %d %s", rec.Code, rec.Body)
	}
	if rec := send("DELETE", "/api/overrides/release", "", page...); rec.Code != http.StatusNoContent {
		t.Fatalf("end: %d %s", rec.Code, rec.Body)
	}
	if rec := send("GET", "/api/overrides", ""); strings.Contains(rec.Body.String(), `"id":"release"`) {
		t.Fatalf("still listed: %s", rec.Body)
	}

	// Without the setting the page has neither the form nor the endpoints.
	h, _ = serve(t, `{"api":{"overrides":{"repo":"o/r"}}}`, true, map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"})
	if rec := request(h, "GET", "/api/hosts", ""); strings.Contains(rec.Body.String(), `"overrides":true`) {
		t.Fatal("the form is offered without api.pageOverrides")
	}
	if rec := send("GET", "/api/overrides", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("/api/overrides without api.pageOverrides: %d", rec.Code)
	}
	if _, err := view.Parse([]byte(`{"api":{"pageOverrides":true}}`)); err == nil {
		t.Fatal("api.pageOverrides without api.overrides is accepted")
	}
}

func TestOverviewHandsOutTokensOnlyWithItsApp(t *testing.T) {
	env := map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"}
	h, _ := serve(t, `{}`, false, env)
	if rec := request(h, "POST", ghapp.TokenPath, view.HostToken("secret", "box")); rec.Code != http.StatusNotFound {
		t.Errorf("without githubApp: %d, want 404", rec.Code)
	}
	h, logs := serve(t, `{"central":{"dir":"`+t.TempDir()+`"},"githubApp":{"clientId":"Iv1.abc","privateKeyFile":"`+writeKey(t)+`"}}`, false, env)
	if rec := request(h, "POST", ghapp.TokenPath, "box.forged"); rec.Code != http.StatusUnauthorized {
		t.Errorf("forged token: %d, want 401", rec.Code)
	}
	if rec := request(h, "POST", ghapp.TokenPath, view.HostToken("secret", "box")); rec.Code != http.StatusBadRequest {
		t.Errorf("empty request of a machine: %d, want 400", rec.Code)
	}
	if !strings.Contains(logs.String(), "through the coordinator") || !strings.Contains(logs.String(), "this overview forwards them") {
		t.Errorf("log: %s", logs)
	}
	// The demo touches nothing real: no key is read.
	if h, _ := serve(t, `{"central":{},"githubApp":{"clientId":"Iv1.abc","privateKeyFile":"/missing.pem"}}`, true, env); request(h, "POST", ghapp.TokenPath, "").Code != http.StatusNotFound {
		t.Error("the demo hands out tokens")
	}
	cfg, _ := view.Parse([]byte(`{"central":{"dir":"` + t.TempDir() + `"},"githubApp":{"clientId":"Iv1.abc","privateKeyFile":"/missing.pem"}}`))
	if _, err := centralService(context.Background(), cfg, func(k string) string { return env[k] }, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil ||
		!strings.Contains(err.Error(), "privateKeyFile") {
		t.Errorf("missing key: %v", err)
	}
	if _, err := view.Parse([]byte(`{"central":{},"githubApp":{"clientId":"Iv1.abc"}}`)); err == nil {
		t.Error("githubApp without key accepted")
	}
	if _, err := view.Parse([]byte(`{"githubApp":{"clientId":"Iv1.abc","privateKeyFile":"k.pem"}}`)); err == nil {
		t.Error("githubApp without the coordinator accepted")
	}
}

// The overview holds no key and no configuration: it only forwards, and says so when the
// coordinator is away.
func TestOverviewForwardsToTheCentralService(t *testing.T) {
	env := map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"}
	cfg, err := view.Parse([]byte(`{"central":{"url":"http://127.0.0.1:1"},"api":{"pageConfig":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := overview(cfg, false, view.Meta{}, func(k string) string { return env[k] }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{ghapp.TokenPath, view.HostConfigPath, "/api/v1/config/hosts", "/api/config/hosts"} {
		if rec := request(h, "GET", p, ""); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "central_unreachable") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec := request(h, "GET", "/api/v1/hosts", view.APIToken("secret", "c", view.APIRead)); rec.Code != http.StatusOK {
		t.Errorf("the overview's own API: %d", rec.Code)
	}
	if _, err := view.Parse([]byte(`{"central":{"url":"http://central:8081/x"}}`)); err == nil {
		t.Error("central.url with a path accepted")
	}
	// The coordinator answers only its own paths, and needs the overview's secret.
	cfg.Central.Dir = t.TempDir()
	c, err := centralService(context.Background(), cfg, func(k string) string { return env[k] }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if request(c, "GET", "/healthz", "").Code != http.StatusOK || request(c, "GET", "/api/v1/hosts", view.APIToken("secret", "c", view.APIRead)).Code != http.StatusNotFound {
		t.Error("the coordinator answers more than its own paths")
	}
	if rec := request(c, "GET", "/api/v1/config/hosts", view.APIToken("secret", "c", view.APIAdmin)); rec.Code != http.StatusOK {
		t.Errorf("settings at the coordinator: %d %s", rec.Code, rec.Body)
	}
	if _, err := centralService(context.Background(), cfg, func(string) string { return "" }, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Error("started without the secret")
	}
}

// The page's settings carry no token: the coordinator takes them only from the overview, which
// vouches for them with a key derived from the shared secret. Whoever reaches the coordinator
// directly, with or without a forged header, gets nothing.
func TestThePagesSettingsReachTheCoordinatorOnlyThroughTheOverview(t *testing.T) {
	env := map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := view.Parse([]byte(`{"coordinator":{"dir":"` + t.TempDir() + `"},"api":{"pageConfig":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := centralService(context.Background(), cfg, func(k string) string { return env[k] }, discard)
	if err != nil {
		t.Fatal(err)
	}
	direct := func(method, path string, header map[string]string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Requested-By", "overview")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		c.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, h := range []map[string]string{nil, {view.OverviewKeyHeader: "forged"}, {view.OverviewKeyHeader: view.OverviewKey("other-secret")}} {
		if code := direct("GET", "/api/config/hosts", h); code != http.StatusForbidden {
			t.Errorf("settings read directly at the coordinator with %v: %d", h, code)
		}
		if code := direct("POST", "/api/config/hosts/evil/token", h); code != http.StatusForbidden {
			t.Errorf("node token issued directly at the coordinator with %v: %d", h, code)
		}
	}
	// Through the overview it works, and a forged header from outside changes nothing.
	srv := httptest.NewServer(c)
	defer srv.Close()
	ocfg, err := view.Parse([]byte(`{"coordinator":{"url":"` + srv.URL + `"},"api":{"pageConfig":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	o, _, err := overview(ocfg, false, view.Meta{}, func(k string) string { return env[k] }, discard)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/config/hosts", nil)
	req.Header.Set(view.OverviewKeyHeader, "forged")
	rec := httptest.NewRecorder()
	o.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("settings through the overview: %d %s", rec.Code, rec.Body)
	}
	// The node's own paths carry no overview key: they are checked with the node's token.
	got := make(chan string, 1)
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got <- r.Header.Get(view.OverviewKeyHeader) }))
	defer probe.Close()
	fwd, err := forwardTo(probe.URL, "secret", discard)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("GET", view.HostConfigPath, nil)
	req.Header.Set(view.OverviewKeyHeader, view.OverviewKey("secret"))
	fwd.ServeHTTP(httptest.NewRecorder(), req)
	if k := <-got; k != "" {
		t.Errorf("a node's request forwarded with the overview key %q", k)
	}
}

// Without api.overrides the coordinator keeps the overrides: the API, the page and the nodes
// reach them through the overview, and nothing needs a repository or a GitHub token.
func TestTheCoordinatorKeepsTheOverrides(t *testing.T) {
	env := map[string]string{"RUNNER_SCHEDULER_REPORT_TOKEN": "secret"}
	h, _ := serve(t, `{"coordinator":{"dir":"`+t.TempDir()+`"},"api":{"pageOverrides":true}}`, false, env)
	send := func(method, path, token, body string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	write := view.APIToken("secret", "agent", view.APIWrite)
	var info api.Info
	if rec := send("GET", "/api/v1", write, ""); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &info) != nil ||
		!info.Overrides.Enabled || !info.Overrides.Writable || info.Overrides.Store != "coordinator" || info.Overrides.Repo != "" {
		t.Fatalf("info: %d %s", rec.Code, rec.Body)
	}
	if rec := send("PUT", "/api/v1/overrides/release", write, `{"classes":["release"],"exclusive":true,"duration":"1h","why":"v2"}`); rec.Code != http.StatusCreated {
		t.Fatalf("set through the API: %d %s", rec.Code, rec.Body)
	}
	if rec := send("PUT", "/api/v1/overrides/x", view.APIToken("secret", "viewer", view.APIRead), `{"hosts":["box"],"pause":true,"duration":"1h","why":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("a read token set an override: %d", rec.Code)
	}
	page := []string{"X-Requested-By", "overview", "Sec-Fetch-Site", "same-origin"}
	if rec := send("PUT", "/api/overrides/laptop-off", "", `{"hosts":["laptop"],"pause":true,"duration":"2h","by":"ana","why":"needs it"}`, page...); rec.Code != http.StatusCreated {
		t.Fatalf("set on the page: %d %s", rec.Code, rec.Body)
	}
	if rec := send("PUT", "/api/overrides/evil", "", `{"hosts":["laptop"],"pause":true,"duration":"2h","why":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("a change not from the page: %d", rec.Code)
	}
	// A node reads them with its report token, as it would read the file at GitHub.
	rec := send("GET", "/api/host/overrides", view.HostToken("secret", "laptop"), "")
	f, err := override.Parse(rec.Body.Bytes())
	if rec.Code != 200 || err != nil || len(f.Overrides) != 2 {
		t.Fatalf("a node reads: %d %s %v", rec.Code, rec.Body, err)
	}
	if etag := rec.Header().Get("ETag"); etag == "" || send("GET", "/api/host/overrides", view.HostToken("secret", "laptop"), "", "If-None-Match", etag).Code != http.StatusNotModified {
		t.Fatalf("unchanged overrides are read again: ETag %q", etag)
	}
	if rec := send("GET", "/api/host/overrides", "laptop.forged", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a forged node token: %d", rec.Code)
	}
	if rec := send("DELETE", "/api/v1/overrides/release", write, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end: %d %s", rec.Code, rec.Body)
	}
	if rec := send("GET", "/api/overrides", "", ""); rec.Code != 200 || strings.Contains(rec.Body.String(), `"release"`) || !strings.Contains(rec.Body.String(), `"laptop-off"`) {
		t.Fatalf("the page's list: %d %s", rec.Code, rec.Body)
	}

	// With api.overrides the repository stays where they live, and the coordinator keeps none.
	cfg, _ := view.Parse([]byte(`{"coordinator":{"dir":"` + t.TempDir() + `"},"api":{"overrides":{"repo":"o/r"}}}`))
	if cfg.OverridesAtCoordinator() {
		t.Fatal("the coordinator keeps the overrides beside api.overrides")
	}
	c, err := centralService(context.Background(), cfg, func(k string) string { return env[k] }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if rec := request(c, "GET", "/api/host/overrides", view.HostToken("secret", "laptop")); rec.Code != http.StatusNotFound {
		t.Fatalf("the coordinator answers overrides it does not keep: %d", rec.Code)
	}
	// An overview without a coordinator answers 404: for its nodes, no overrides.
	h, _ = serve(t, `{}`, false, env)
	if rec := request(h, "GET", "/api/host/overrides", view.HostToken("secret", "laptop")); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), override.NotKeptCode) {
		t.Fatalf("an overview without coordinator: %d %s", rec.Code, rec.Body)
	}
}
