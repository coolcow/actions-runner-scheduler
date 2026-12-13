package view

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/manager"
)

func TestParseFillsDefaults(t *testing.T) {
	c, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8080" || c.TokenEnv != "RUNNER_SCHEDULER_REPORT_TOKEN" || c.StaleSeconds != 60 || c.ForgetDays != 7 || c.MaxHosts != 64 {
		t.Fatalf("defaults %+v", c)
	}
	if _, err := Parse([]byte(`{"peers":[]}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newRegistry(t *testing.T) (*Registry, *clock) {
	t.Helper()
	cfg, _ := Parse([]byte(`{"maxHosts":3}`))
	r := NewRegistry(cfg, "secret")
	c := &clock{time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	r.now = c.now
	return r, c
}

// report sends st with the token of its host; secret is the overview's secret ("secret" in
// newRegistry), or a whole token when it contains a dot.
func report(t *testing.T, r http.Handler, secret string, st manager.State) int {
	t.Helper()
	b, _ := json.Marshal(st)
	req := httptest.NewRequest("POST", "/api/report", bytes.NewReader(b))
	token := secret
	if !strings.Contains(secret, ".") {
		token = HostToken(secret, st.Host)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

func state(host, lifetime string, busy int) manager.State {
	return manager.State{Status: manager.Status{Host: host, Lifetime: lifetime,
		Classes: []manager.ClassStatus{{Name: "check", Busy: busy, Runners: busy}}}}
}

func status(r *Registry) map[string]string {
	m := map[string]string{}
	for _, h := range r.Overview().Hosts {
		m[h.Name] = h.Status
	}
	return m
}

func TestHostsRegisterThemselvesAndAgeByLifetime(t *testing.T) {
	r, c := newRegistry(t)
	h := Handler(r, r, nil, Meta{Version: "v-test", ProjectURL: "https://example.com/src"})
	if code := report(t, h, "wrong", state("dev", config.LifetimePermanent, 0)); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	if code := report(t, h, "secret", state("Bad Name", config.LifetimePermanent, 0)); code != 401 {
		t.Fatalf("bad name (no valid token for it): %d", code)
	}
	for _, st := range []manager.State{
		state("dev", config.LifetimePermanent, 0),
		state("desktop", config.LifetimeTemporary, 0),
		state("laptop", config.LifetimeTemporary, 1),
	} {
		if code := report(t, h, "secret", st); code != 200 {
			t.Fatalf("%s: %d", st.Host, code)
		}
	}
	if code := report(t, h, "secret", state("fourth", config.LifetimePermanent, 0)); code != 429 {
		t.Fatalf("over maxHosts: %d", code)
	}
	if got := status(r); got["dev"] != HostOK || got["desktop"] != HostOK || got["laptop"] != HostOK {
		t.Fatalf("fresh %v", got)
	}

	c.t = c.t.Add(2 * time.Minute)
	got := status(r)
	if got["dev"] != HostLost || got["desktop"] != HostOff || got["laptop"] != HostLost {
		t.Fatalf("silent %v (want permanent lost, idle temporary off, busy temporary lost)", got)
	}

	c.t = c.t.Add(8 * 24 * time.Hour)
	got = status(r)
	if _, ok := got["desktop"]; ok || got["dev"] != HostLost {
		t.Fatalf("after 8 days %v (temporary forgotten, permanent kept)", got)
	}
}

func TestEachHostHasItsOwnToken(t *testing.T) {
	r, _ := newRegistry(t)
	r.cfg.Revoked = []string{"gone"}
	dev := state("dev", config.LifetimePermanent, 0)
	if code := report(t, r, "secret", dev); code != 200 {
		t.Fatalf("own token: %d", code)
	}
	if code := report(t, r, HostToken("secret", "other"), dev); code != 403 {
		t.Fatalf("token of another host: %d", code)
	}
	if code := report(t, r, "dev.0000", dev); code != 401 {
		t.Fatalf("forged token: %d", code)
	}
	req := httptest.NewRequest("POST", "/api/report", strings.NewReader(`{"host":"dev"}`))
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("the overview's secret itself: %d", rec.Code)
	}
	if code := report(t, r, "secret", state("gone", config.LifetimePermanent, 0)); code != 403 {
		t.Fatalf("revoked: %d", code)
	}
	if a, b := HostToken("secret", "dev"), HostToken("secret", "dev"); a != b || !strings.HasPrefix(a, "dev.") {
		t.Fatalf("token %q %q", a, b)
	}
}

func TestSignOffShowsLeftAndIsForgottenLater(t *testing.T) {
	r, c := newRegistry(t)
	st := state("dev", config.LifetimePermanent, 0)
	st.Leaving = true
	report(t, r, "secret", st)
	c.t = c.t.Add(time.Hour)
	if got := status(r); got["dev"] != HostLeft {
		t.Fatalf("%v", got)
	}
	c.t = c.t.Add(8 * 24 * time.Hour)
	if got := status(r); len(got) != 0 {
		t.Fatalf("signed-off host kept: %v", got)
	}
}

func TestHandlerServesPageDataAndNothingElse(t *testing.T) {
	d := NewDemo()
	d.Now = func() time.Time { return time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC) }
	h := Handler(d, nil, nil, Meta{Version: "v1.2.3", ProjectURL: "https://example.com/src"})
	get := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	if rec := get("GET", "/"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "actions-runner-scheduler") {
		t.Fatalf("page %d", rec.Code)
	}
	var o Overview
	if err := json.Unmarshal(get("GET", "/api/hosts").Body.Bytes(), &o); err != nil || !o.Demo || len(o.Hosts) != 3 ||
		o.Version != "v1.2.3" || o.ProjectURL != "https://example.com/src" {
		t.Fatalf("hosts %v %+v", err, o)
	}
	if rec := get("POST", "/api/report"); rec.Code == 204 {
		t.Fatal("demo accepts reports")
	}
	if rec := get("GET", "/other"); rec.Code != 404 {
		t.Fatalf("unknown path %d", rec.Code)
	}
}

func TestExampleConfigsAreValid(t *testing.T) {
	plain, err := Load("../../examples/view.json")
	if err != nil || plain.API != nil || plain.Updates {
		t.Fatalf("examples/view.json: %v %+v", err, plain)
	}
	full, err := Load("../../examples/view-api.json")
	if err != nil || full.API == nil || full.API.Overrides == nil || !full.Updates {
		t.Fatalf("examples/view-api.json: %v %+v", err, full)
	}
}

func TestEmptyOverviewHasAnEmptyHostList(t *testing.T) {
	r, _ := newRegistry(t)
	rec := httptest.NewRecorder()
	Handler(r, r, nil, Meta{}).ServeHTTP(rec, httptest.NewRequest("GET", "/api/hosts", nil))
	if !strings.Contains(rec.Body.String(), `"hosts":[]`) {
		t.Fatalf("empty overview: %s", rec.Body.String())
	}
}

// The page loads its script and style sheet as files, so the content policy can forbid inline
// script: text from a workflow that got into the page as markup would not run.
func TestPageIsServedWithAStrictContentPolicy(t *testing.T) {
	r, _ := newRegistry(t)
	h := Handler(r, r, r, Meta{})
	get := func(path string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	types := map[string]string{"/": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/app.css": "text/css; charset=utf-8",
		"/manifest.webmanifest": "application/manifest+json", "/icon.svg": "image/svg+xml", "/icon-192.png": "image/png",
		"/icon-512.png": "image/png", "/icon-maskable-512.png": "image/png", "/apple-touch-icon.png": "image/png"}
	for path, typ := range types {
		rec := get(path)
		if rec.Code != 200 || rec.Header().Get("Content-Type") != typ || rec.Body.Len() == 0 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}
		etag := rec.Header().Get("ETag")
		if etag == "" || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: ETag %q, Cache-Control %q", path, etag, rec.Header().Get("Cache-Control"))
		}
		if again := get(path, "If-None-Match", etag); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Fatalf("%s with its ETag: %d", path, again.Code)
		}
	}
	for _, path := range []string{"/", "/app.js", "/api/hosts", "/healthz", "/nope"} {
		hd := get(path).Header()
		csp := hd.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'self'") ||
			!strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe") {
			t.Fatalf("%s: content policy %q", path, csp)
		}
		if hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("X-Frame-Options") != "DENY" || hd.Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("%s: headers %v", path, hd)
		}
	}

	// What the policy forbids must not be in the page, or it would silently stop working.
	html, _ := static.ReadFile("static/index.html")
	for _, bad := range []string{"<style", "style=", "onclick", "onload", "javascript:", "<script>"} {
		if strings.Contains(string(html), bad) {
			t.Errorf("index.html has %q, which the content policy blocks", bad)
		}
	}
	js, _ := static.ReadFile("static/app.js")
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", `setAttribute("style"`} {
		if strings.Contains(string(js), bad) {
			t.Errorf("app.js uses %s: build the DOM with el(), never from strings", bad)
		}
	}
}

func TestReportLargerThanTheLimitIsRefused(t *testing.T) {
	r, _ := newRegistry(t)
	st := state("build-1", config.LifetimePermanent, 0)
	st.Skipped = map[string]string{"x": strings.Repeat("y", maxReport)}
	if code := report(t, r, "secret", st); code != http.StatusBadRequest {
		t.Fatalf("a report of more than %d bytes: %d", maxReport, code)
	}
	if len(r.Overview().Hosts) != 0 {
		t.Fatal("the host registered with a report that was refused")
	}
}

func TestPageCanBeInstalledAsAnApp(t *testing.T) {
	r, _ := newRegistry(t)
	h := Handler(r, r, r, Meta{})
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	html := get("/").Body.String()
	// Behind a login the browser must send its cookies for the manifest, or it gets the login page.
	if !strings.Contains(html, `<link rel="manifest" href="manifest.webmanifest" crossorigin="use-credentials">`) {
		t.Fatal("index.html does not link the manifest with credentials")
	}
	if csp := get("/").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "manifest-src 'self'") {
		t.Fatalf("the content policy blocks the manifest: %q", csp)
	}
	var m struct {
		Name      string
		ShortName string `json:"short_name"`
		StartURL  string `json:"start_url"`
		Display   string
		Icons     []struct{ Src, Sizes, Type, Purpose string }
	}
	rec := get("/manifest.webmanifest")
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name == "" || m.ShortName == "" || m.StartURL != "./" || m.Display != "standalone" {
		t.Fatalf("manifest: %+v", m)
	}
	// Chrome installs only with a 192 and a 512 pixel icon.
	sizes := map[string]bool{}
	for _, ic := range m.Icons {
		if got := get("/" + ic.Src); got.Code != 200 || got.Header().Get("Content-Type") != ic.Type {
			t.Errorf("icon %s: %d %s", ic.Src, got.Code, got.Header().Get("Content-Type"))
		}
		sizes[ic.Sizes] = true
	}
	if !sizes["192x192"] || !sizes["512x512"] {
		t.Fatalf("icon sizes %v", sizes)
	}
	for _, link := range []string{"icon.svg", "apple-touch-icon.png"} {
		if !strings.Contains(html, `href="`+link+`"`) || get("/"+link).Code != 200 {
			t.Errorf("%s is not linked or not served", link)
		}
	}
}
