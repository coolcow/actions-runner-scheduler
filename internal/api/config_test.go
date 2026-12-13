package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/coolcow/actions-runner-scheduler/internal/central"
	"github.com/coolcow/actions-runner-scheduler/internal/view"
)

var adminToken = view.APIToken(secret, "ops", view.APIAdmin)

func withCentral(t *testing.T, e *env) *central.Store {
	t.Helper()
	s, err := central.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e.srv.SetCentral(s)
	return s
}

const webClass = `{"name": "web", "repo": "https://github.com/example-org/web", "labels": ["web"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}`

func TestConfigurationNeedsLevelAdmin(t *testing.T) {
	e := setup(t, `{}`)
	withCentral(t, e)
	admin := 0
	for _, r := range e.srv.Routes() {
		if r.Level != view.APIAdmin {
			continue
		}
		admin++
		if !strings.HasPrefix(r.Path, "/api/v1/config/") {
			t.Errorf("%s %s needs level admin outside /config", r.Method, r.Path)
		}
		path := strings.ReplaceAll(r.Path, "{name}", "build-1")
		for _, token := range []string{readToken, writeToken} {
			if a := e.do(r.Method, path, token, `{"document": {}}`); a.code != http.StatusForbidden || a.errorCode() != "not_admin" {
				t.Errorf("%s %s with a lower level: %d %s", r.Method, r.Path, a.code, a.body)
			}
		}
	}
	if admin != 8 {
		t.Fatalf("%d operations need level admin, want 8", admin)
	}
	// An admin token may do what write and read may.
	if a := e.get("/api/v1/hosts", adminToken); a.code != http.StatusOK {
		t.Fatalf("admin reads hosts: %d", a.code)
	}
	if c := decode[Info](t, e.get("/api/v1", adminToken)).Client; c != (Client{Name: "ops", Level: "admin"}) {
		t.Fatalf("client %+v", c)
	}
}

func TestConfigurationSetReadAndGoBack(t *testing.T) {
	e := setup(t, `{}`)
	withCentral(t, e)
	if a := e.get("/api/v1/config/hosts", adminToken); a.code != 200 || decode[ConfigHosts](t, a).Hosts == nil {
		t.Fatalf("empty list: %d %s", a.code, a.body)
	}
	if a := e.get("/api/v1/config/hosts/build-1", adminToken); a.code != 404 || a.errorCode() != "not_found" {
		t.Fatalf("unknown machine: %d %s", a.code, a.body)
	}
	for body, want := range map[string]int{
		`[]`:                            400,
		`{"document": []}`:              400,
		`{"document": {}, "extra": 1}`:  400,
		`{"document": {"classes": []}}`: 422,
		`{"document": {"name": "x", "classes": [` + webClass + `]}}`: 422,
	} {
		if a := e.do("PUT", "/api/v1/config/hosts/build-1", adminToken, body); a.code != want || a.errorCode() != "invalid" {
			t.Errorf("%s: %d %s, want %d", body, a.code, a.body, want)
		}
	}
	first := `{"document": {"reserveCpus": 1, "classes": [` + webClass + `]}}`
	if a := e.do("PUT", "/api/v1/config/hosts/build-1", adminToken, first); a.code != 201 {
		t.Fatalf("new: %d %s", a.code, a.body)
	}
	if a := e.do("PUT", "/api/v1/config/hosts/build-1", adminToken, strings.Replace(first, `"reserveCpus": 1`, `"reserveCpus": 2`, 1)); a.code != 200 {
		t.Fatalf("change: %d %s", a.code, a.body)
	}
	doc := decode[ConfigDocument](t, e.get("/api/v1/config/hosts/build-1", adminToken)).Document.(map[string]any)
	if doc["reserveCpus"] != 2.0 {
		t.Fatalf("doc %v", doc)
	}
	h := decode[ConfigHistory](t, e.get("/api/v1/config/hosts/build-1/history", adminToken))
	if len(h.Versions) != 1 || h.Versions[0].By != "ops" || h.Versions[0].Document.(map[string]any)["reserveCpus"] != 1.0 {
		t.Fatalf("history %+v", h)
	}
	if hosts := decode[ConfigHosts](t, e.get("/api/v1/config/hosts", adminToken)).Hosts; len(hosts) != 1 || hosts[0] != "build-1" {
		t.Fatalf("hosts %v", hosts)
	}
	if !strings.Contains(e.logs.String(), "client=ops") {
		t.Errorf("changes are logged with the client: %s", e.logs)
	}

	// Shared classes.
	if a := e.get("/api/v1/config/classes", adminToken); a.code != 200 || !strings.Contains(a.body, `"classes":[]`) {
		t.Fatalf("no classes yet: %s", a.body)
	}
	webCheck := strings.ReplaceAll(webClass, `"web"`, `"web-check"`)
	if a := e.do("PUT", "/api/v1/config/classes", adminToken, `{"document": {"classes": [`+webCheck+`]}}`); a.code != 200 {
		t.Fatalf("classes: %d %s", a.code, a.body)
	}
	if a := e.get("/api/v1/config/classes/history", adminToken); a.code != 200 || len(decode[ConfigHistory](t, a).Versions) != 0 {
		t.Fatalf("history of the first version: %s", a.body)
	}

	// The example of the document is a configuration the server takes.
	for _, ex := range anySlice(at(spec(), "components", "schemas", "ConfigDocument", "examples")) {
		body, _ := json.Marshal(ex)
		if a := e.do("PUT", "/api/v1/config/hosts/build-2", adminToken, string(body)); a.code != 201 {
			t.Errorf("the example %s is refused: %d %s", body, a.code, a.body)
		}
	}
}

func TestMachineTokens(t *testing.T) {
	e := setup(t, `{}`)
	e.srv.cfg.Revoked = []string{"old"}
	a := e.do("POST", "/api/v1/config/hosts/build-3/token", adminToken, "")
	if a.code != 200 || decode[MachineToken](t, a) != (MachineToken{Host: "build-3", Token: view.HostToken(secret, "build-3")}) {
		t.Fatalf("%d %s", a.code, a.body)
	}
	if a := e.do("POST", "/api/v1/config/hosts/old/token", adminToken, ""); a.code != 422 {
		t.Fatalf("revoked name: %d %s", a.code, a.body)
	}
}

func TestConfigurationIsOffWithoutCentral(t *testing.T) {
	e := setup(t, `{}`)
	for _, path := range []string{"/api/v1/config/hosts", "/api/v1/config/classes", "/api/v1/config/hosts/build-1/history"} {
		if a := e.get(path, adminToken); a.code != http.StatusNotImplemented || a.errorCode() != "not_enabled" {
			t.Errorf("%s: %d %s", path, a.code, a.body)
		}
	}
}

func TestThePageChangesTheConfigurationOnlyFromItself(t *testing.T) {
	e := setup(t, `{}`)
	withCentral(t, e)
	page := e.srv.ConfigPage()
	send := func(method, path, body string, fromPage bool) int {
		req, _ := http.NewRequest(method, path, strings.NewReader(body))
		if fromPage {
			req.Header.Set("X-Requested-By", "overview")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := &recorder{header: http.Header{}}
		page.ServeHTTP(rec, req)
		return rec.code
	}
	body := `{"document": {"classes": [` + webClass + `]}}`
	if code := send("PUT", "/api/config/hosts/build-1", body, false); code != http.StatusForbidden {
		t.Fatalf("a change from elsewhere: %d", code)
	}
	if code := send("PUT", "/api/config/hosts/build-1", body, true); code != http.StatusCreated {
		t.Fatalf("a change from the page: %d", code)
	}
	if code := send("GET", "/api/config/hosts/build-1", "", false); code != http.StatusOK {
		t.Fatalf("read: %d", code)
	}
	if code := send("POST", "/api/config/hosts/build-9/token", "", true); code != http.StatusOK {
		t.Fatalf("token from the page: %d", code)
	}
	if h := decode[ConfigHistory](t, e.get("/api/v1/config/hosts/build-1/history", adminToken)); len(h.Versions) != 0 {
		t.Fatalf("history %+v", h)
	}
}

type recorder struct {
	header http.Header
	code   int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(code int)        { r.code = code }
