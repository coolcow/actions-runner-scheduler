package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// tool calls a tool as the owner of token and returns its text and whether it failed.
func runTool(t *testing.T, s *server, token, name string, arguments map[string]any) (text string, failed bool) {
	t.Helper()
	m := send(t, s, token, modernRequest("tools/call", call(name, arguments)))
	if m.Error != nil {
		t.Fatalf("%s: %s", name, m.raw)
	}
	return m.text(), m.Result["isError"] == true
}

// The recorded hosts cover what a host can report: a job that waits behind an exclusive class,
// a class that pauses after failed starts, a class without a connection to GitHub, a runner
// that works on a job from before a restart, a host that fell silent and one that signed off.
// All spans are against the clock of the overview in the answer, 12:00.
const wantStatus = `host build-1: ok, permanent, version v1.1.0 (not the scheduler of the overview: needs an update); CPU 4 of 6 used, memory 6144 of 9800 MB
  class release-build (example-org/app) priority 1 (under override release): 1 running, 0 waiting, exclusive
    runner release-build-build-1-7f3a: example-org/app "build / linux" run 4711, for 12m, CPU 3.1 of 4, memory 5200 of 6144 MB (AT ITS MEMORY LIMIT)
  class app-check (example-org/app) priority 5: 0 running, 2 waiting plus 1 that GitHub took back to assign anew (their place is kept), waiting because class release-build is exclusive
  class docs (example-org/docs) priority 7: 0 running, 1 waiting, waiting because 2 runner start(s) in a row failed, next try 2026-11-09T12:04:00Z
  override release (priority 1, exclusive for release-build) until 2026-11-09T15:00:00Z by release manager: release 2.4 goes out today

host gpu-1: LOST (silent although it should report; last report 10m ago), temporary, version v1.2.0; CPU 4 of 12 used, memory 16384 of 48000 MB, GPU nvidia
  class gpu-smoke (example-org/app) priority 3: 1 running, 0 waiting, NO CONNECTION TO GITHUB for 20m (GitHub refuses the token): no job arrives for this class
    runner gpu-smoke-gpu-1-19c2: busy with a job from before the scheduler restarted, for 50m

host laptop-1: left (its scheduler was stopped on purpose 2h ago), temporary, version v1.2.0; CPU 0 of 2 used, memory 0 of 3900 MB, outside its schedule: no new jobs until 2026-11-09T18:00:00Z`

func TestStatusDescribesTheHosts(t *testing.T) {
	s, f := newServer(t)
	text, failed := runTool(t, s, readToken, "status", nil)
	if failed || text != wantStatus {
		t.Fatalf("status:\n%s\n\nwant:\n%s", text, wantStatus)
	}
	// Arguments it does not have are no reason to fail: some clients send a placeholder.
	if text, failed := runTool(t, s, readToken, "status", map[string]any{"random_string": "x"}); failed || text != wantStatus {
		t.Fatalf("status with an argument: %s", text)
	}
	if got := f.asked(); !slices.Contains(got, "GET /api/v1/hosts as laptop") {
		t.Fatalf("calls of the API: %v", got)
	}
}

func TestStatusOfHostsInOtherStates(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	evening := now.Add(6 * time.Hour)
	for want, h := range map[string]host{
		"host new-1: ok\n\n": {Name: "new-1", Status: "ok"},
		// A scheduler from before it reported its version is not the overview's either.
		"host desk-1: off (a temporary host, idle and silent; last report 1d 2h ago), temporary, version unknown (not the scheduler of the overview: needs an update); CPU 0 of 4 used, memory 0 of 8192 MB\n\n": {
			Name: "desk-1", Status: "off", LastSeen: now.Add(-26 * time.Hour), State: &state{Lifetime: "temporary", Accepting: true, Budget: budget{CPU: 4, MemoryMB: 8192}}},
		"host desk-2: ok, temporary, version v1; CPU 0 of 0 used, memory 0 of 0 MB, takes new jobs until 2026-11-09T18:00:00Z\n\n": {
			Name: "desk-2", Status: "ok", LastSeen: now, State: &state{Lifetime: "temporary", Version: "v1", SchedulerVersion: "abc", Accepting: true, Until: &evening}},
		"host odd-1: moving\n\n": {Name: "odd-1", Status: "moving"},
	} {
		var b strings.Builder
		writeHost(&b, h, now, "abc")
		if b.String() != want {
			t.Errorf("got  %q\nwant %q", b.String(), want)
		}
	}
	// Every reason why a job waits has its sentence; one the API adds later shows as it is.
	for reason, want := range map[string]string{
		"budget":   "waiting because the budget is full: the next runner needs 2 CPU and 2048 MB, free are 1 CPU and 0 MB",
		"reserved": "waiting because budget that frees up is reserved for the more urgent class deploy",
		"max":      "waiting because the class runs its maximum number of runners",
		"paused":   "waiting because an override pauses it here",
		"novel":    "waiting because novel",
	} {
		c := class{Name: "c", Waiting: 1, Paused: reason == "paused"}
		c.Hold = &struct {
			Reason  string `json:"reason"`
			Blocker string `json:"blocker"`
			Free    budget `json:"free"`
			Need    budget `json:"need"`
		}{Reason: reason, Blocker: "deploy", Free: budget{CPU: 1, MemoryMB: -200}, Need: budget{CPU: 2, MemoryMB: 2048}}
		var b strings.Builder
		writeClass(&b, c, now)
		if !strings.HasSuffix(b.String(), want+"\n") || strings.Contains(b.String(), "()") {
			t.Errorf("%s: %q", reason, b.String())
		}
	}
}

func TestStatusWithoutHosts(t *testing.T) {
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"time":"2026-11-09T12:00:00Z","hosts":[]}`))
	}))
	defer empty.Close()
	a, err := newAPI(empty.URL, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{api: a, log: quiet, now: time.Now}
	if text, err := status(context.Background(), s, caller{token: readToken}, nil); err != nil || text != "no host has reported to the overview yet" {
		t.Fatalf("status: %q %v", text, err)
	}
}

func TestPrioList(t *testing.T) {
	s, _ := newServer(t)
	text, failed := runTool(t, s, readToken, "prio_list", nil)
	want := "ID       FOR            EFFECT                 UNTIL                           BY               WHY\n" +
		"release  release-build  priority 1, exclusive  2026-11-09T15:00:00Z (3h left)  release manager  release 2.4 goes out today"
	if failed || text != want {
		t.Fatalf("prio_list:\n%s\nwant:\n%s", text, want)
	}

	// No overrides, and an entry of the file that someone broke by hand.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"time":"2026-11-09T12:00:00Z","overrides":[],"invalid":["entry 2: until is missing"]}`))
	}))
	defer other.Close()
	a, err := newAPI(other.URL, quiet)
	if err != nil {
		t.Fatal(err)
	}
	text, err = prioList(context.Background(), &server{api: a, log: quiet, now: time.Now}, caller{token: readToken}, nil)
	if err != nil || text != "no overrides in force\nignored entry of the override file: entry 2: until is missing" {
		t.Fatalf("prio_list: %q %v", text, err)
	}
}

func TestPrioSetAndClear(t *testing.T) {
	s, f := newServer(t)
	// The arguments of the recorded request, and the id that goes into the URL.
	arguments := map[string]any{"id": "docs-later", "repos": []string{"example-org/docs"}, "hosts": []string{"build-1"},
		"pause": true, "duration": "90m", "why": "docs can wait"}

	text, failed := runTool(t, s, writeToken, "prio_set", arguments)
	if failed || text != "added override docs-later: paused for example-org/docs on build-1 until 2026-11-09T13:30:00Z, set by ci. The hosts apply it within a minute." {
		t.Fatalf("prio_set: %s", text)
	}
	if text, failed := runTool(t, s, writeToken, "prio_set", arguments); failed || !strings.HasPrefix(text, "replaced override docs-later: ") {
		t.Fatalf("prio_set again: %s", text)
	}
	if got := f.asked(); !slices.Equal(got, []string{"PUT /api/v1/overrides/docs-later as ci", "PUT /api/v1/overrides/docs-later as ci"}) {
		t.Fatalf("calls of the API: %v", got)
	}

	if text, failed := runTool(t, s, writeToken, "prio_clear", map[string]any{"id": "docs-later"}); failed || text != "ended override docs-later. The hosts apply it within a minute." {
		t.Fatalf("prio_clear: %s", text)
	}
	// What the API refuses is the tool's answer, in the API's words, for the model to act on.
	if text, failed := runTool(t, s, writeToken, "prio_clear", map[string]any{"id": "nope"}); !failed || text != `no override "nope" in force` {
		t.Fatalf("prio_clear of nothing: %s", text)
	}
	if text, failed := runTool(t, s, writeToken, "prio_set", map[string]any{"id": "x", "why": "no selection"}); !failed ||
		text != "classes, repos or hosts are required; priority, exclusive or pause is required" {
		t.Fatalf("prio_set that breaks a rule: %s", text)
	}
	if text, failed := runTool(t, s, readToken, "prio_set", arguments); !failed || text != "the token of laptop has level read; this needs level write" {
		t.Fatalf("prio_set with level read: %s", text)
	}
	// An id with characters of a path stays one segment of the URL.
	f.asked()
	runTool(t, s, writeToken, "prio_clear", map[string]any{"id": "../hosts/build-1/update"})
	if got := f.asked(); !slices.Equal(got, []string{"DELETE /api/v1/overrides/..%2Fhosts%2Fbuild-1%2Fupdate as ci"}) {
		t.Fatalf("an id with slashes: %v", got)
	}
}

func TestArgumentsAreChecked(t *testing.T) {
	s, f := newServer(t)
	for name, c := range map[string]struct {
		tool      string
		arguments any
		want      string
	}{
		"a misspelled argument":     {"prio_set", map[string]any{"id": "x", "why": "y", "exclusiv": true}, `unknown argument "exclusiv"`},
		"the wrong type":            {"prio_set", map[string]any{"id": "x", "why": "y", "priority": "high"}, `argument "priority" has the wrong type: it is a string`},
		"a list that is a string":   {"prio_set", map[string]any{"id": "x", "why": "y", "hosts": "build-1"}, `argument "hosts" has the wrong type: it is a string`},
		"no id":                     {"prio_set", map[string]any{"why": "y", "pause": true, "hosts": []string{"build-1"}}, "id is required: the name of the override, like release"},
		"no arguments at all":       {"prio_set", nil, "id is required: the name of the override, like release"},
		"arguments that are a list": {"prio_set", []string{"x"}, "the arguments must be a JSON object"},
		"clear without an id":       {"prio_clear", map[string]any{}, "id is required: the name of the override, as prio_list shows it"},
		"clear with more":           {"prio_clear", map[string]any{"id": "x", "force": true}, `unknown argument "force"`},
	} {
		p := map[string]any{"name": c.tool}
		if c.arguments != nil {
			p["arguments"] = c.arguments
		}
		m := send(t, s, writeToken, modernRequest("tools/call", p))
		if m.Error != nil || m.Result["isError"] != true || m.text() != c.want {
			t.Errorf("%s: %s", name, m.raw)
		}
	}
	if got := f.asked(); len(got) != 0 {
		t.Fatalf("a call with wrong arguments reached the API: %v", got)
	}
}

func TestSpans(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Hour:                           "under a minute",
		20 * time.Second:                     "under a minute",
		40 * time.Second:                     "1m",
		45 * time.Minute:                     "45m",
		3 * time.Hour:                        "3h",
		150 * time.Minute:                    "2h 30m",
		24 * time.Hour:                       "1d",
		28*time.Hour + 20*time.Minute:        "1d 4h",
		7*24*time.Hour - 10*time.Second:      "7d",
		50*time.Hour + 59*time.Minute + 3e10: "2d 3h",
	} {
		if got := span(d); got != want {
			t.Errorf("span(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestVersionsAndUpdate(t *testing.T) {
	s, f := newServer(t)
	text, failed := runTool(t, s, readToken, "versions", nil)
	for _, want := range []string{
		"overview: v1.2.0",
		"coordinator: v1.2.0",
		"updater: ok, follows releases, updates on request; newer version v1.3.0 is out (update what=overview)",
		"  service view: 0a1b2c3",
		"host build-1 (",
	} {
		if failed || !strings.Contains(text, want) {
			t.Fatalf("versions lacks %q:\n%s", want, text)
		}
	}
	f.asked()

	// all: the overview is behind, so it goes first and no host is asked.
	if text, failed := runTool(t, s, writeToken, "update", map[string]any{"what": "all"}); failed || !strings.HasPrefix(text, "the overview goes first to v1.3.0") {
		t.Fatalf("update all: %s", text)
	}
	if got := strings.Join(f.asked(), "; "); strings.Contains(got, "/hosts/") || !strings.Contains(got, "POST /api/v1/services/update as ci") {
		t.Fatalf("update all asked: %s", got)
	}
	if text, failed := runTool(t, s, writeToken, "update", map[string]any{"what": "overview"}); failed || !strings.Contains(text, "to v1.3.0") {
		t.Fatalf("update overview: %s", text)
	}
	if text, failed := runTool(t, s, writeToken, "update", map[string]any{"what": "build-1"}); failed || text != "host build-1 takes the request with its next report and updates to v1.2.0" {
		t.Fatalf("update build-1: %s", text)
	}
	if text, failed := runTool(t, s, writeToken, "update", map[string]any{"what": "gpu-1"}); !failed || !strings.Contains(text, "no update in its host.json") {
		t.Fatalf("update of a host without update: %s", text)
	}
	if text, failed := runTool(t, s, writeToken, "update", map[string]any{}); !failed || !strings.HasPrefix(text, "what is required") {
		t.Fatalf("update without what: %s", text)
	}
	// A read token is not offered the tool and cannot call it.
	if text, failed := runTool(t, s, readToken, "update", map[string]any{"what": "overview"}); !failed || text == "" {
		t.Fatalf("update with level read: %s", text)
	}
}
