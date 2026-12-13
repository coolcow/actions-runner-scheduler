package update

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	mu      sync.Mutex
	checked []string
	applied []string
	jobs    []Job
	check   error
	apply   error
	same    bool
}

func newUpdater(auto bool, f *fake) *Updater {
	return &Updater{Auto: auto, Current: "aaa1111", CurrentScheduler: "aaa1111",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Check: func(_ context.Context, from, target string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.checked = append(f.checked, from+"->"+target)
			if f.same {
				return "", f.check
			}
			return target + "-full", f.check
		},
		Apply: func(_ context.Context, j Job) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.applied = append(f.applied, j.Version)
			f.jobs = append(f.jobs, j)
			return f.apply
		},
	}
}

func TestOnlyARequestUpdatesWithoutAuto(t *testing.T) {
	f := &fake{}
	u := newUpdater(false, f)
	u.Handle(context.Background(), Order{Version: "bbb2222", SchedulerVersion: "bbb2222"})
	u.Wait()
	if len(f.applied) != 0 {
		t.Fatal("updated without request")
	}
	u.Handle(context.Background(), Order{Version: "bbb2222", Request: "r1"})
	u.Wait()
	if strings.Join(f.applied, ",") != "bbb2222" || f.checked[0] != "aaa1111->bbb2222" {
		t.Fatalf("checked %v applied %v", f.checked, f.applied)
	}
	if st := u.Status(); st.Request != "r1" || st.State != Current {
		t.Fatalf("status %+v", st)
	}
	// The same request again (the overview repeats it until it sees it taken) does nothing.
	u.Handle(context.Background(), Order{Version: "bbb2222", Request: "r1"})
	u.Wait()
	if len(f.applied) != 1 {
		t.Fatal("request handled twice")
	}
}

func TestAutoFollowsTheOverviewOncePerVersion(t *testing.T) {
	f := &fake{apply: errors.New("pull failed")}
	u := newUpdater(true, f)
	same := Order{Version: "ccc3333", SchedulerVersion: "aaa1111"} // only the page changed
	u.Handle(context.Background(), same)
	u.Wait()
	if len(f.applied) != 0 {
		t.Fatal("updated although the scheduler is the same")
	}
	newer := Order{Version: "ddd4444", SchedulerVersion: "ddd4444"}
	for range 3 {
		u.Handle(context.Background(), newer)
		u.Wait()
	}
	if len(f.applied) != 1 {
		t.Fatalf("a failed auto update was retried: %v", f.applied)
	}
	if st := u.Status(); st.State != Failed || !strings.Contains(st.Message, "pull failed") || !st.Auto {
		t.Fatalf("status %+v", st)
	}
	// A request from the page tries again.
	u.Handle(context.Background(), Order{Version: "ddd4444", SchedulerVersion: "ddd4444", Request: "r2"})
	u.Wait()
	if len(f.applied) != 2 {
		t.Fatal("request did not retry")
	}
}

func TestNoUpdateToAnOlderOrUnknownVersion(t *testing.T) {
	f := &fake{check: errors.New("older")}
	u := newUpdater(false, f)
	u.Handle(context.Background(), Order{Version: "eee5555", Request: "r1"})
	u.Wait()
	if len(f.applied) != 0 || u.Status().State != Failed {
		t.Fatalf("applied %v status %+v", f.applied, u.Status())
	}
	u.Handle(context.Background(), Order{Version: "dev", Request: "r2"})
	u.Wait()
	if len(f.checked) != 1 || u.Status().State != Failed {
		t.Fatalf("dev build accepted as target: %+v", u.Status())
	}
	f2 := &fake{same: true}
	u2 := newUpdater(false, f2)
	u2.Handle(context.Background(), Order{Version: "aaa1111", Request: "r1"})
	u2.Wait()
	if len(f2.applied) != 0 || u2.Status().State != Current {
		t.Fatalf("status %+v", u2.Status())
	}
}

func TestCheckComparesAtGitHub(t *testing.T) {
	status := "ahead"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/repos/example-org/scheduler/commits/bbb2222":
			_, _ = io.WriteString(w, `{"sha":"bbb2222full"}`)
		case "/repos/example-org/scheduler/compare/aaa1111...bbb2222full":
			_, _ = io.WriteString(w, `{"status":"`+status+`"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	g := &GitHub{Repo: "example-org/scheduler", Token: "tok", API: srv.URL}
	ctx := context.Background()
	if sha, err := g.Check(ctx, "aaa1111", "bbb2222"); err != nil || sha != "bbb2222full" {
		t.Fatal(sha, err)
	}
	if sha, err := g.Check(ctx, "", "bbb2222"); err != nil || sha != "bbb2222full" {
		t.Fatal("local build", sha, err)
	}
	status = "identical"
	if sha, err := g.Check(ctx, "aaa1111", "bbb2222"); err != nil || sha != "" {
		t.Fatal("identical", sha, err)
	}
	for _, s := range []string{"behind", "diverged"} {
		status = s
		if _, err := g.Check(ctx, "aaa1111", "bbb2222"); err == nil {
			t.Fatal(s, "accepted")
		}
	}
	if _, err := g.Check(ctx, "aaa1111", "zzz9999"); err == nil {
		t.Fatal("unknown target accepted")
	}
	for s, want := range map[string]bool{"ahead": true, "identical": false, "behind": false, "diverged": false} {
		status = s
		if newer, err := g.Newer(ctx, "aaa1111", "bbb2222full"); err != nil || newer != want {
			t.Fatal("Newer", s, newer, err)
		}
	}
	if _, err := g.Newer(ctx, "aaa1111", "zzz9999"); err == nil {
		t.Fatal("unknown target compared")
	}
}

// A host tells the page whether the overview's build is ahead of its own, so that the page offers
// an update only when it brings the host forward: an overview on an older commit gets no button.
func TestTheHostComparesWithTheOverviewsBuild(t *testing.T) {
	var mu sync.Mutex
	var compared []string
	var fail error
	newer := map[string]bool{"bbb2222": true, "ccc3333": false}
	f := &fake{}
	u := newUpdater(true, f)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	u.Now = func() time.Time { return now }
	u.Newer = func(_ context.Context, from, target string) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		compared = append(compared, from+"->"+target)
		return newer[target], fail
	}
	handle := func(o Order) *Comparison {
		u.Handle(context.Background(), o)
		u.Wait()
		return u.Status().Compared
	}
	// Only the page changed: nothing to compare, nothing to show.
	if c := handle(Order{Version: "ddd4444", SchedulerVersion: "aaa1111"}); c != nil || len(compared) != 0 {
		t.Fatalf("compared %v: %+v", compared, c)
	}
	// An older overview: the host says so, and with auto it does not try to go back.
	if c := handle(Order{Version: "ccc3333"}); c == nil || c.Version != "ccc3333" || c.Newer {
		t.Fatalf("older overview: %+v", c)
	}
	handle(Order{Version: "ccc3333"})
	if len(compared) != 1 || len(f.checked) != 0 || u.Status().State != "" {
		t.Fatalf("compared %v checked %v status %+v", compared, f.checked, u.Status())
	}
	// A newer overview: compared once, and auto follows it with the next report.
	if c := handle(Order{Version: "bbb2222"}); c == nil || !c.Newer {
		t.Fatalf("newer overview: %+v", c)
	}
	handle(Order{Version: "bbb2222"})
	if len(compared) != 2 || strings.Join(f.applied, ",") != "bbb2222" {
		t.Fatalf("compared %v applied %v", compared, f.applied)
	}
	// A failed comparison shows nothing and is tried again only after a while.
	fail = errors.New("GitHub down")
	if c := handle(Order{Version: "eee5555"}); c != nil {
		t.Fatalf("failed comparison shown: %+v", c)
	}
	handle(Order{Version: "eee5555"})
	if len(compared) != 3 {
		t.Fatalf("retried at once: %v", compared)
	}
	now = now.Add(compareAgain)
	fail = nil
	newer["eee5555"] = true
	if c := handle(Order{Version: "eee5555"}); c == nil || !c.Newer || len(compared) != 4 {
		t.Fatalf("not retried: %v %+v", compared, c)
	}
}

// The helper gets what it needs to check the image and to mark its container: the commit that
// GitHub resolved the version to, and the request from the page.
func TestTheHelperGetsTheCommitAndTheRequest(t *testing.T) {
	f := &fake{}
	u := newUpdater(false, f)
	u.Handle(context.Background(), Order{Version: "bbb2222", Request: "r1"})
	u.Wait()
	if len(f.jobs) != 1 || f.jobs[0] != (Job{Version: "bbb2222", Commit: "bbb2222-full", Request: "r1"}) {
		t.Fatalf("jobs %+v", f.jobs)
	}
	// A request whose name is not one the overview gives is not taken: it would become a label.
	for _, odd := range []string{"r 2", "r2\n", strings.Repeat("r", 65), "r=2"} {
		u.Handle(context.Background(), Order{Version: "bbb2222", Request: odd})
		u.Wait()
	}
	if len(f.jobs) != 1 || u.Status().Request != "r1" {
		t.Fatalf("an odd request was taken: %+v, status %+v", f.jobs, u.Status())
	}
}

// A scheduler that starts after an update learns from the helper's container how it ended.
func TestResumeAfterAFailedUpdate(t *testing.T) {
	f := &fake{}
	u := newUpdater(true, f)
	ended := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	u.Resume(Record{Target: "ddd4444", Request: "r1", Failed: true, Time: ended,
		Message: "the new scheduler did not stay up (it was restarted 3 time(s) within 30s): the host is back on the previous version"})
	st := u.Status()
	if st.State != Failed || st.Target != "ddd4444" || st.Request != "r1" || !st.Time.Equal(ended) || !strings.Contains(st.Message, "back on the previous version") {
		t.Fatalf("status %+v", st)
	}
	// The old scheduler runs again and the overview still names the version that failed: with
	// auto it must not try it over and over, and the request it already took is not new.
	order := Order{Version: "ddd4444", SchedulerVersion: "ddd4444", Request: "r1"}
	for range 3 {
		u.Handle(context.Background(), order)
		u.Wait()
	}
	if len(f.applied) != 0 {
		t.Fatalf("the failed version was tried again: %v", f.applied)
	}
	// A new press of the button tries again, and so does a newer version.
	order.Request = "r2"
	u.Handle(context.Background(), order)
	u.Wait()
	u.Handle(context.Background(), Order{Version: "eee5555", SchedulerVersion: "eee5555", Request: "r2"})
	u.Wait()
	if strings.Join(f.applied, ",") != "ddd4444,eee5555" {
		t.Fatalf("applied %v", f.applied)
	}
}

func TestResumeWhileTheHelperStillWatches(t *testing.T) {
	f := &fake{}
	u := newUpdater(true, f)
	u.Current, u.CurrentScheduler = "ddd4444", "ddd4444" // the new scheduler
	u.Resume(Record{Target: "ddd4444", Request: "r1", Running: true})
	if st := u.Status(); st.State != Running || st.Target != "ddd4444" || st.Request != "r1" {
		t.Fatalf("status %+v", st)
	}
	// Nothing else starts while the update is being confirmed, not even on request.
	u.Handle(context.Background(), Order{Version: "eee5555", SchedulerVersion: "eee5555", Request: "r2"})
	u.Wait()
	if len(f.applied) != 0 {
		t.Fatalf("an update started while another was running: %v", f.applied)
	}
	ended := time.Date(2026, 11, 9, 12, 0, 30, 0, time.UTC)
	u.Resume(Record{Target: "ddd4444", Request: "r1", Time: ended})
	if st := u.Status(); st.State != Current || st.Message != "updated to ddd4444" || !st.Time.Equal(ended) {
		t.Fatalf("status %+v", st)
	}
}

// fakeDocker is a docker CLI for the helper: it logs its calls, answers what the image says about
// its commit from the file "revision" and what the scheduler's container does from "state", and
// fails the calls whose first word is in the file "fail".
func fakeDocker(t *testing.T, revision, state string) (h *Helper, dir string, calls func() string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
DIR='` + dir + `'
echo "$@" >> "$DIR/calls"
if [ "$1" = login ]; then cat >> "$DIR/calls"; echo >> "$DIR/calls"; fi
if grep -qx "$1" "$DIR/fail" 2>/dev/null; then echo "docker: $1 failed" >&2; exit 1; fi
case "$*" in
  "image inspect "*) cat "$DIR/revision";;
  *" ps --all --quiet "*) echo c0ffee;;
  "inspect --type container "*) cat "$DIR/state";;
esac
`
	for name, content := range map[string]string{"docker": script, "revision": revision, "state": state} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h = &Helper{Dir: dir, Image: "ghcr.io/example-org/scheduler:bbb2222", Revision: "bbb2222full", Local: "scheduler:local",
		Previous: "sha256:0ld", Registry: "ghcr.io", User: "token", Project: "sched", Files: []string{dir + "/compose.yml"},
		Service: "scheduler", Out: io.Discard, Docker: filepath.Join(dir, "docker"), Settle: 60 * time.Millisecond, Poll: 10 * time.Millisecond}
	return h, dir, func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return string(b)
	}
}

func TestHelperPullsChecksTagsAndRecreatesOnlyTheScheduler(t *testing.T) {
	h, dir, calls := fakeDocker(t, "bbb2222full\n", "running 0 \n")
	h.Token = "secret-token"
	if err := h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	up := "compose -p sched -f " + dir + "/compose.yml up -d --no-build --no-deps scheduler\n"
	want := "login ghcr.io -u token --password-stdin\nsecret-token\n" +
		"pull --quiet ghcr.io/example-org/scheduler:bbb2222\n" +
		`image inspect --format {{index .Config.Labels "org.opencontainers.image.revision"}} ghcr.io/example-org/scheduler:bbb2222` + "\n" +
		"tag ghcr.io/example-org/scheduler:bbb2222 scheduler:local\n" + up +
		"compose -p sched -f " + dir + "/compose.yml ps --all --quiet scheduler\n" +
		"inspect --type container --format {{.State.Status}} {{.RestartCount}} {{if .State.Health}}{{.State.Health.Status}}{{end}} c0ffee\n"
	got := calls()
	if !strings.HasPrefix(got, want) {
		t.Fatalf("calls:\n%s\nwant first:\n%s", got, want)
	}
	// It watched for the whole time and then left the new scheduler alone.
	if strings.Count(got, "inspect --type container") < 3 || strings.Count(got, up) != 1 || strings.Contains(got, "sha256:0ld") {
		t.Fatalf("calls:\n%s", got)
	}
}

func TestHelperChangesNothingWhenThePullOrTheImageIsWrong(t *testing.T) {
	for name, tc := range map[string]struct {
		revision, fail, want string
	}{
		"pull fails":         {"bbb2222full\n", "pull", "docker pull"},
		"another commit":     {"0ther\n", "", "was built from commit 0ther, not from bbb2222full"},
		"no label":           {"\n", "", "does not say which commit it was built from"},
		"inspect fails":      {"bbb2222full\n", "image", "docker image inspect"},
		"the login is wrong": {"bbb2222full\n", "login", "docker login ghcr.io"},
	} {
		h, dir, calls := fakeDocker(t, tc.revision, "running 0 \n")
		if tc.fail == "login" {
			h.Token = "secret-token"
		}
		_ = os.WriteFile(filepath.Join(dir, "fail"), []byte(tc.fail+"\n"), 0o644)
		err := h.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
		if got := calls(); strings.Contains(got, "tag ") || strings.Contains(got, "compose") {
			t.Errorf("%s: went on:\n%s", name, got)
		}
	}
}

func TestHelperGoesBackWhenTheNewSchedulerDoesNotStayUp(t *testing.T) {
	for state, want := range map[string]string{
		"running 2 \n":          "it was restarted 2 time(s)",
		"restarting 0 \n":       "its container is restarting",
		"exited 0 \n":           "its container is exited",
		"running 0 unhealthy\n": "its health check fails",
		"created 0 \n":          "its container is still created",
	} {
		h, dir, calls := fakeDocker(t, "bbb2222full\n", state)
		err := h.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "the host is back on the previous version") {
			t.Errorf("%q: err = %v", state, err)
		}
		up := "compose -p sched -f " + dir + "/compose.yml up -d --no-build --no-deps scheduler\n"
		if got := calls(); !strings.HasSuffix(got, "tag sha256:0ld scheduler:local\n"+up) || strings.Count(got, up) != 2 {
			t.Errorf("%q: calls:\n%s", state, got)
		}
	}
	// A container that is healthy, or still starting when the time is up, is fine.
	for _, state := range []string{"running 0 healthy\n", "running 0 starting\n"} {
		h, _, calls := fakeDocker(t, "bbb2222full\n", state)
		if err := h.Run(context.Background()); err != nil || strings.Contains(calls(), "sha256:0ld") {
			t.Errorf("%q: err = %v, calls:\n%s", state, err, calls())
		}
	}
}

func TestHelperSaysSoWhenItCannotGoBackEither(t *testing.T) {
	// Without a previous image there is nothing to go back to.
	h, _, calls := fakeDocker(t, "bbb2222full\n", "running 3 \n")
	h.Previous = ""
	err := h.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the new scheduler does not stay up") || strings.Contains(calls(), "tag sha256") {
		t.Fatalf("err = %v, calls:\n%s", err, calls())
	}
	// The way back fails too: the message says what to do by hand.
	h, dir, _ := fakeDocker(t, "bbb2222full\n", "running 3 \n")
	h.Poll = time.Millisecond
	script := filepath.Join(dir, "docker")
	b, _ := os.ReadFile(script)
	// The second tag, the one back to the previous image, fails.
	patched := strings.Replace(string(b), `case "$*" in`, `if [ "$*" = "tag sha256:0ld scheduler:local" ]; then exit 1; fi`+"\n"+`case "$*" in`, 1)
	if err := os.WriteFile(script, []byte(patched), 0o755); err != nil {
		t.Fatal(err)
	}
	err = h.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "going back to the previous image failed too") || !strings.Contains(err.Error(), "docker compose up -d --build") {
		t.Fatalf("err = %v", err)
	}
}

// Without -revision and with a negative settle time the helper does what it always did.
func TestHelperWithoutChecks(t *testing.T) {
	h, _, calls := fakeDocker(t, "", "exited 1 \n")
	h.Revision, h.Settle = "", -1
	if err := h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := calls(); strings.Contains(got, "inspect") || strings.Contains(got, " ps ") {
		t.Fatalf("calls:\n%s", got)
	}
}

func TestRegistryOf(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/example-org/scheduler": "ghcr.io",
		"registry.local:5000/a/b":       "registry.local:5000",
		"example-org/scheduler":         "docker.io",
		"localhost:5000/scheduler":      "localhost:5000",
	} {
		if got := RegistryOf(image); got != want {
			t.Errorf("%s: %s, want %s", image, got, want)
		}
	}
}
