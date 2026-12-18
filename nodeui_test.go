package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/manager"
)

func TestLogTailKeepsTheLastLines(t *testing.T) {
	tail := newLogTail(3)
	if got := tail.Lines(); len(got) != 0 {
		t.Fatalf("empty tail = %q", got)
	}
	for i := 1; i <= 2; i++ {
		fmt.Fprintf(tail, "line %d\n", i)
	}
	if got := strings.Join(tail.Lines(), "|"); got != "line 1|line 2" {
		t.Fatalf("lines = %q", got)
	}
	fmt.Fprint(tail, "line 3\nline 4\n")
	fmt.Fprint(tail, "line 5\n")
	if got := strings.Join(tail.Lines(), "|"); got != "line 3|line 4|line 5" {
		t.Fatalf("lines = %q", got)
	}
}

func TestRotatingFileStaysWithinItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "arsch.log")
	f, err := openRotatingFile(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 39) + "\n"
	for range 10 {
		if _, err := f.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + ".1"} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() > 100 {
			t.Errorf("%s has %d bytes, more than 100", p, st.Size())
		}
	}
	if _, err := os.Stat(path + ".2"); !os.IsNotExist(err) {
		t.Errorf("a third file was kept: %v", err)
	}
	// Opened again, it goes on where it was.
	f, err = openRotatingFile(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.size == 0 {
		t.Error("size of the existing file not counted")
	}
}

func TestNodeLogGoesToTheFileInsteadOfTheConsole(t *testing.T) {
	var console, file strings.Builder
	tail := newLogTail(5)
	fmt.Fprint(nodeLog(&console, &file, tail), "hello\n")
	if console.Len() != 0 || file.String() != "hello\n" || len(tail.Lines()) != 1 {
		t.Fatalf("console %q, file %q, tail %q", console.String(), file.String(), tail.Lines())
	}
	console.Reset()
	fmt.Fprint(nodeLog(&console, nil, nil), "hi\n")
	if console.String() != "hi\n" {
		t.Fatalf("console %q", console.String())
	}
}

func TestStatusPageServesPageAndLog(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("next " + r.URL.Path)) })
	tail := newLogTail(5)
	fmt.Fprint(tail, "level=INFO msg=started\n")
	h := statusPage(next, tail, "", false)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") || !strings.Contains(rec.Body.String(), "Actions Runner Scheduler") {
		t.Fatalf("page: %s %q", ct, rec.Body.String()[:min(80, rec.Body.Len())])
	}

	local := func(path, host, from string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host, r.RemoteAddr = host, from
		return r
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, local("/log", "127.0.0.1:8095", "127.0.0.1:50000"))
	var body struct{ Lines []string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Lines) != 1 {
		t.Fatalf("log: %v %q", err, rec.Body.String())
	}

	// Not to another machine, nor to a page that renamed itself to the node's address.
	for _, r := range []*http.Request{local("/log", "192.168.1.5:8095", "192.168.1.9:50000"), local("/log", "evil.example:8095", "127.0.0.1:50000")} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusNotFound {
			t.Errorf("log for %s from %s: %d", r.Host, r.RemoteAddr, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, local("/log", "localhost:8095", "[::1]:50000"))
	if rec.Code != http.StatusOK {
		t.Errorf("log for localhost: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	if rec.Body.String() != "next /status" {
		t.Fatalf("status: %q", rec.Body.String())
	}

	// Without a tail (Linux nodes) there is no log.
	rec = httptest.NewRecorder()
	statusPage(next, nil, "", false).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/log", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("log without tail: %d", rec.Code)
	}
}

func TestTrayTipSaysWhatTheNodeDoes(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip(err)
	}
	now := time.Date(2026, 12, 18, 14, 0, 0, 0, paris)
	tonight := time.Date(2026, 12, 18, 22, 0, 0, 0, paris)
	monday := time.Date(2026, 12, 21, 19, 0, 0, 0, paris)
	for _, tc := range []struct {
		name string
		s    manager.Status
		want string
	}{
		{"idle", manager.Status{Host: "build-1", Accepting: true}, "build-1: idle"},
		{"busy", manager.Status{Host: "build-1", Accepting: true, Classes: []manager.ClassStatus{{Busy: 1, Waiting: 2}, {Busy: 1}}},
			"build-1: 2 jobs running, 2 waiting"},
		{"one", manager.Status{Host: "build-1", Accepting: false, Until: &tonight, Classes: []manager.ClassStatus{{Busy: 1}}},
			"build-1: 1 job running, 0 waiting"},
		{"paused today", manager.Status{Host: "build-1", Until: &tonight}, "build-1: paused until 22:00"},
		{"paused till monday", manager.Status{Host: "build-1", Until: &monday}, "build-1: paused until Mon 19:00"},
		{"paused", manager.Status{Host: "build-1"}, "build-1: paused"},
	} {
		got := trayTip(tc.s, now)
		if got != "Actions Runner Scheduler\n"+tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	long := trayTip(manager.Status{Host: strings.Repeat("a", 200), Accepting: true}, now)
	if n := len([]rune(long)); n > 127 {
		t.Errorf("tip of %d characters", n)
	}
}

func TestStatusURL(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:8095": "http://127.0.0.1:8095/",
		"0.0.0.0:8095":   "http://localhost:8095/",
		"[::]:9000":      "http://localhost:9000/",
	} {
		a, err := net.ResolveTCPAddr("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := statusURL(a); got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
	if !windowsNode {
		if ln, err := listenStatus(""); ln != nil || err != nil {
			t.Errorf("a Linux node without statusAddr listens: %v %v", ln, err)
		}
	}
}

func TestOverviewLinkLeadsToThisNode(t *testing.T) {
	report := &config.Report{URL: "https://overview.example/arsch/api/report"}
	for _, tc := range []struct {
		name string
		host *config.Host
		link string
		edit bool
	}{
		{"no overview", &config.Host{Name: "build-1"}, "", false},
		{"reports only", &config.Host{Name: "build-1", Report: report}, "https://overview.example/arsch/#flow/build-1", false},
		{"configured by the coordinator", &config.Host{Name: "build 1", Report: report, Central: &config.Central{}},
			"https://overview.example/arsch/#settings/nodes/build%201", true},
		{"root path", &config.Host{Name: "build-1", Report: &config.Report{URL: "http://10.0.0.1:8080/api/report"}, Central: &config.Central{}},
			"http://10.0.0.1:8080/#settings/nodes/build-1", true},
		{"no user info", &config.Host{Name: "build-1", Report: &config.Report{URL: "https://user:secret@overview.example/api/report"}},
			"https://overview.example/#flow/build-1", false},
	} {
		link, edit := overviewLink(tc.host)
		if link != tc.link || edit != tc.edit {
			t.Errorf("%s: %q %v, want %q %v", tc.name, link, edit, tc.link, tc.edit)
		}
	}
}

func TestStatusPageGivesTheOverviewLink(t *testing.T) {
	next := http.NotFoundHandler()
	get := func(h http.Handler) map[string]any {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/overview", nil))
		var o map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil {
			t.Fatalf("overview: %v %q", err, rec.Body.String())
		}
		return o
	}
	if o := get(statusPage(next, nil, "https://overview.example/#settings/nodes/build-1", true)); o["url"] != "https://overview.example/#settings/nodes/build-1" || o["edit"] != true {
		t.Errorf("with overview: %v", o)
	}
	if o := get(statusPage(next, nil, "", false)); len(o) != 0 {
		t.Errorf("without overview: %v", o)
	}
}
