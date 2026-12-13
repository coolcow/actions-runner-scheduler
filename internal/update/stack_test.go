package update

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLatestFollowsReleasesOrGreenCommitsOnMain(t *testing.T) {
	checks := map[string]string{
		"ccc3333full": `{"total_count":2,"check_runs":[{"status":"completed","conclusion":"success"},{"status":"in_progress","conclusion":null}]}`,
		"bbb2222full": `{"total_count":2,"check_runs":[{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"skipped"}]}`,
	}
	forbidden := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/repos/example-org/scheduler/releases/latest":
			_, _ = io.WriteString(w, `{"tag_name":"v1.4.0"}`)
		case p == "/repos/example-org/scheduler/commits/v1.4.0":
			_, _ = io.WriteString(w, `{"sha":"eee5555full"}`)
		case p == "/repos/example-org/scheduler/commits" && r.URL.Query().Get("sha") == "main":
			_, _ = io.WriteString(w, `[{"sha":"ccc3333full"},{"sha":"bbb2222full"},{"sha":"aaa1111full"}]`)
		case strings.HasSuffix(p, "/check-runs") && forbidden:
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
		case strings.HasSuffix(p, "/check-runs"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/example-org/scheduler/commits/"), "/check-runs")
			body, ok := checks[sha]
			if !ok {
				body = `{"total_count":0,"check_runs":[]}`
			}
			_, _ = io.WriteString(w, body)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	g := &GitHub{Repo: "example-org/scheduler", API: srv.URL}
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	ctx := context.Background()

	a, err := g.Latest(ctx, FollowReleases, now)
	if err != nil || *a != (Available{Version: "v1.4.0", Commit: "eee5555full", Checks: ChecksRelease, Checked: now}) {
		t.Fatalf("release: %+v %v", a, err)
	}
	// The newest commit still runs a check: the one before it, all green, is the newest.
	a, err = g.Latest(ctx, FollowMain, now)
	if err != nil || *a != (Available{Version: "bbb2222", Commit: "bbb2222full", Checks: ChecksPassed, Checked: now}) {
		t.Fatalf("main: %+v %v", a, err)
	}
	// A token that may not read checks: the newest commit, marked as not checked.
	forbidden = true
	if a, err = g.Latest(ctx, FollowMain, now); err != nil || a.Version != "ccc3333" || a.Checks != ChecksUnknown {
		t.Fatalf("main without checks: %+v %v", a, err)
	}
	// No green commit at all.
	forbidden = false
	delete(checks, "bbb2222full")
	if _, err = g.Latest(ctx, FollowMain, now); err == nil || !strings.Contains(err.Error(), "has passed all its checks") {
		t.Fatalf("no green commit: %v", err)
	}
}

func TestAnOrderWithAutoMakesTheHostFollow(t *testing.T) {
	f := &fake{}
	u := newUpdater(false, f)
	u.Handle(context.Background(), Order{Version: "bbb2222"})
	u.Wait()
	if len(f.applied) != 0 || u.Status().Auto {
		t.Fatalf("updated without auto: %v", f.applied)
	}
	u.Handle(context.Background(), Order{Version: "bbb2222", Auto: true})
	u.Wait()
	if len(f.applied) != 1 || !u.Status().Auto {
		t.Fatalf("the overview's auto did not make the host follow: %v %+v", f.applied, u.Status())
	}
}

func TestHelperUpdatesSeveralServicesTogetherAndPrunes(t *testing.T) {
	h, dir, calls := fakeDocker(t, "bbb2222full\n", "running 0 \n")
	h.Targets = []Target{
		{Service: "view", Image: "ghcr.io/example-org/view:bbb2222", Local: "ghcr.io/example-org/view:main", Previous: "sha256:0ldview"},
		{Service: "coordinator", Image: "ghcr.io/example-org/view:bbb2222", Local: "ghcr.io/example-org/view:main", Previous: "sha256:0ldview"},
		{Service: "mcp", Image: "ghcr.io/example-org/mcp:bbb2222", Local: "ghcr.io/example-org/mcp:main", Previous: "sha256:0ldmcp"},
	}
	h.Prune = true
	// The fake answers every image ID question with sha256:new, and lists three tags.
	script := filepath.Join(dir, "docker")
	b, _ := os.ReadFile(script)
	patched := strings.Replace(string(b), `case "$*" in`, `case "$*" in
  "image inspect --format {{.Id}} "*:previous) echo sha256:older;;
  "image inspect --format {{.Id}} "*) echo sha256:new;;
  "image ls "*) printf 'sha256:new main\nsha256:new bbb2222\nsha256:0ldview previous\nsha256:older aaa1111\nsha256:ancient <none>\n';;`, 1)
	if err := os.WriteFile(script, []byte(patched), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := calls()
	for _, want := range []string{
		"pull --quiet ghcr.io/example-org/view:bbb2222\n",
		"pull --quiet ghcr.io/example-org/mcp:bbb2222\n",
		"tag sha256:0ldview ghcr.io/example-org/view:previous\n",
		"tag sha256:0ldmcp ghcr.io/example-org/mcp:previous\n",
		"compose -p sched -f " + dir + "/compose.yml up -d --no-build --no-deps view coordinator mcp\n",
		"image rm ghcr.io/example-org/view:aaa1111\n",
		"image rm sha256:older\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Count(got, "pull --quiet ghcr.io/example-org/view:bbb2222") != 1 {
		t.Errorf("pulled the same image twice:\n%s", got)
	}
	for _, kept := range []string{"view:main\n", "view:bbb2222\n", "view:previous\n", "<none>"} {
		if strings.Contains(got, "image rm ghcr.io/example-org/"+kept) {
			t.Errorf("removed %s:\n%s", kept, got)
		}
	}
	if strings.Contains(got, "image rm") && strings.Index(got, "image rm") < strings.Index(got, " up -d") {
		t.Errorf("removed images before the update was good:\n%s", got)
	}
}

func TestHelperTakesAllServicesBackWhenOneDoesNotStayUp(t *testing.T) {
	h, dir, calls := fakeDocker(t, "bbb2222full\n", "running 2 \n")
	h.Targets = []Target{
		{Service: "view", Image: "ghcr.io/example-org/view:bbb2222", Local: "view:main", Previous: "sha256:0ldview"},
		{Service: "mcp", Image: "ghcr.io/example-org/mcp:bbb2222", Local: "mcp:main", Previous: "sha256:0ldmcp"},
	}
	err := h.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "view: it was restarted 2 time(s)") || !strings.Contains(err.Error(), "back on the previous version") {
		t.Fatalf("err = %v", err)
	}
	want := "tag sha256:0ldview view:main\ntag sha256:0ldmcp mcp:main\ncompose -p sched -f " + dir + "/compose.yml up -d --no-build --no-deps view mcp\n"
	if got := calls(); !strings.HasSuffix(got, want) || strings.Contains(got, "image rm") {
		t.Fatalf("calls:\n%s", got)
	}
}

func TestRepository(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/example-org/view:main":        "ghcr.io/example-org/view",
		"localhost:5000/view:v1":               "localhost:5000/view",
		"localhost:5000/view":                  "localhost:5000/view",
		"ghcr.io/example-org/view@sha256:abcd": "ghcr.io/example-org/view",
		"view":                                 "view",
	} {
		if got := Repository(image); got != want {
			t.Errorf("%s: %s, want %s", image, got, want)
		}
	}
}
