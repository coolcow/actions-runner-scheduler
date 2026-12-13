package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// lockedBuffer is a buffer that two goroutines may use.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestTheURLOfTheOverview(t *testing.T) {
	for in, want := range map[string]string{
		"https://runners.example.org":               "https://runners.example.org",
		"https://runners.example.org/":              "https://runners.example.org",
		"https://runners.example.org/api/v1":        "https://runners.example.org",
		"https://runners.example.org/api/v1/":       "https://runners.example.org",
		"http://view:8080":                          "http://view:8080",
		"https://example.org/runners":               "https://example.org/runners",
		"runners.example.org":                       "",
		"ftp://runners.example.org":                 "",
		"https://":                                  "",
		"https://runners.example.org/?token=x":      "",
		"https://runners.example.org/#top":          "",
		"://":                                       "",
		"https://user:password@runners.example.org": "",
		"": "",
	} {
		a, err := newAPI(in, quiet)
		switch {
		case want == "" && err == nil:
			t.Errorf("%q is taken as a URL", in)
		case want != "" && (err != nil || a.base != want):
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestEveryCallCarriesTheCallersToken(t *testing.T) {
	_, f := newServer(t)
	a, err := newAPI(f.srv.URL, quiet)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if i, err := a.info(ctx, writeToken); err != nil || i.Client.Name != "ci" || !i.canWrite() || i.Version != "v1.2.0" || i.SchedulerVersion != "abc1234" {
		t.Fatalf("info: %+v %v", i, err)
	}
	if l, err := a.hosts(ctx, readToken); err != nil || len(l.Hosts) != 3 || l.Time.IsZero() || l.Hosts[0].State.Classes[0].RunnerList[0].Job.RunID != 4711 {
		t.Fatalf("hosts: %+v %v", l, err)
	}
	if l, err := a.overrides(ctx, readToken); err != nil || len(l.Overrides) != 1 || *l.Overrides[0].Priority != 1 || l.Time.IsZero() {
		t.Fatalf("overrides: %+v %v", l, err)
	}
	if err := a.reachable(ctx); err != nil {
		t.Fatalf("reachable: %v", err)
	}
	if got := strings.Join(f.asked(), "; "); got != "GET /api/v1 as ci; GET /api/v1/hosts as laptop; GET /api/v1/overrides as laptop" {
		t.Fatalf("calls: %s", got)
	}
	// An answer that is no success is an error with the API's code and message.
	_, err = a.info(ctx, "nobody.x")
	if errorCode(err) != "unauthorized" || err.Error() != "this is not an API token of this overview" {
		t.Fatalf("an unknown token: %v", err)
	}
	if _, err = a.hosts(ctx, busyToken); errorCode(err) != "rate_limited" || err.Error() != "more than 120 requests a minute; try again in 7 s" {
		t.Fatalf("over the request rate: %v", err)
	}
	if err := a.clearOverride(ctx, readToken, "release"); errorCode(err) != "read_only" {
		t.Fatalf("a change with level read: %v", err)
	}
}

func TestAnswersThatAreNotTheAPI(t *testing.T) {
	// A login page in front of the overview answers with a redirect. The token must not follow.
	var followed atomic.Bool
	login := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer login.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, login.URL+"/?rd="+r.URL.Path, http.StatusFound)
	}))
	defer proxy.Close()
	a, err := newAPI(proxy.URL, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.info(context.Background(), writeToken)
	if errorCode(err) != "http" || !strings.Contains(err.Error(), "login page") || followed.Load() {
		t.Fatalf("a redirect: %v, followed %v", err, followed.Load())
	}

	// A web server that knows no API, and one whose answer is not what the API promises.
	for name, h := range map[string]http.HandlerFunc{
		"not found":  http.NotFound,
		"a web page": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>hello</html>")) },
		"a list":     func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) },
	} {
		srv := httptest.NewServer(h)
		a, err := newAPI(srv.URL, quiet)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.info(context.Background(), writeToken); err == nil || strings.Contains(err.Error(), writeToken) {
			t.Errorf("%s: %v", name, err)
		}
		srv.Close()
	}

	// A caller that gave up is not an overview that is down.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.info(ctx, writeToken); err != context.Canceled {
		t.Fatalf("a cancelled call: %v", err)
	}
}
