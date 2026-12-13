package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/runtime"
	"github.com/coolcow/actions-runner-scheduler/internal/update"
)

// updateDocker is a docker CLI for the updates of a scheduler in the compose project "sched":
// `docker inspect` answers with the file "self" for the scheduler's own container and with the
// file "helper" for the helper container of the last update (no such file: no such container),
// and `docker wait` returns once the file "done" exists.
func updateDocker(t *testing.T) (d runtime.Docker, dir string, calls func() string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
DIR='` + dir + `'
echo "$*" >> "$DIR/calls"
case "$*" in
  "inspect --type container sched-update")
    [ -e "$DIR/helper" ] || { echo "Error response from daemon: No such container: sched-update" >&2; exit 1; }
    cat "$DIR/helper";;
  "inspect --type container "*) cat "$DIR/self";;
  "logs "*) cat "$DIR/logs";;
  "wait "*) while [ ! -e "$DIR/done" ]; do sleep 0.02; done; echo 0;;
  run*) printf %s "$RUNNER_SCHEDULER_UPDATE_TOKEN" > "$DIR/token";;
esac
`
	self := `[{"Id":"0123456789abcdef","Image":"sha256:feed","Config":{"Image":"scheduler:local","Labels":{
  "com.docker.compose.project":"sched","com.docker.compose.project.working_dir":"/srv/sched",
  "com.docker.compose.project.config_files":"/srv/sched/compose.yml","com.docker.compose.service":"scheduler"}},
 "Mounts":[{"Source":"/var/run/docker.sock","Destination":"/var/run/docker.sock"}]}]`
	for name, content := range map[string]string{"docker": script, "self": self} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return runtime.Docker{Binary: filepath.Join(dir, "docker")}, dir, func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return string(b)
	}
}

func helperRecord(running bool, exit int) string {
	state := `"Running":false,"ExitCode":` + map[int]string{0: "0", 1: "1"}[exit] + `,"FinishedAt":"2026-11-09T12:00:30Z"`
	if running {
		state = `"Running":true,"ExitCode":0,"FinishedAt":"0001-01-01T00:00:00Z"`
	}
	return `[{"State":{` + state + `},"Config":{"Labels":{"actions-runner-scheduler.update":"sched",
 "actions-runner-scheduler.update.target":"bbb2222","actions-runner-scheduler.update.request":"r1"}}}]`
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// The scheduler hands the helper everything it needs to check the image and to go back: the
// commit GitHub resolved, and the image that runs now.
func TestTheUpdateStartsTheHelperWithCommitAndPreviousImage(t *testing.T) {
	d, dir, calls := updateDocker(t)
	t.Setenv("PULL_TOKEN", "pull-secret")
	u := newUpdater(context.Background(), &config.Update{Image: "ghcr.io/example-org/scheduler", RegistryTokenEnv: "PULL_TOKEN"}, nil, d, quiet)
	if st := u.Status(); st.State != "" {
		t.Fatalf("a status without a record of an update: %+v", st)
	}
	u.Check = func(context.Context, string, string) (string, error) { return "bbb2222full", nil }
	u.Handle(context.Background(), update.Order{Version: "bbb2222", Request: "r1"})
	u.Wait()
	got := calls()
	for _, want := range []string{
		"rm -f sched-update\n",
		"run --sig-proxy=false --name sched-update --label actions-runner-scheduler.update=sched " +
			"--label actions-runner-scheduler.update.target=bbb2222 --label actions-runner-scheduler.update.request=r1 ",
		" sha256:feed update -image ghcr.io/example-org/scheduler:bbb2222 -revision bbb2222full -local scheduler:local " +
			"-previous sha256:feed -dir /srv/sched -project sched -service scheduler -files /srv/sched/compose.yml -prune\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in the calls:\n%s", want, got)
		}
	}
	if strings.Contains(got, "pull-secret") {
		t.Errorf("the registry token is in an argument list:\n%s", got)
	}
	if token, _ := os.ReadFile(filepath.Join(dir, "token")); string(token) != "pull-secret" {
		t.Errorf("the helper got the token %q", token)
	}
}

// After a failed update the old scheduler runs again and says what happened.
func TestASchedulerLearnsAtStartHowTheLastUpdateEnded(t *testing.T) {
	d, dir, _ := updateDocker(t)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("helper", helperRecord(false, 1))
	write("logs", "updating scheduler in /srv/sched\nthe new scheduler did not stay up (it was restarted 4 time(s) within 30s): the host is back on the previous version\n")
	u := newUpdater(context.Background(), &config.Update{Auto: true, Image: "ghcr.io/example-org/scheduler"}, nil, d, quiet)
	st := u.Status()
	if st.State != update.Failed || st.Target != "bbb2222" || st.Request != "r1" || !strings.Contains(st.Message, "back on the previous version") ||
		!st.Time.Equal(time.Date(2026, 11, 9, 12, 0, 30, 0, time.UTC)) {
		t.Fatalf("status %+v", st)
	}
}

// The new scheduler starts while the helper still watches it: the update counts as running
// until the helper is done.
func TestASchedulerThatIsBeingWatchedReportsTheUpdateAsRunning(t *testing.T) {
	d, dir, _ := updateDocker(t)
	write := func(name, content string) {
		t.Helper()
		// Written next to the file and moved over it, so a reader never sees half of it.
		tmp := filepath.Join(dir, name+".tmp")
		if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	write("helper", helperRecord(true, 0))
	write("logs", "updating scheduler in /srv/sched\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u := newUpdater(ctx, &config.Update{Image: "ghcr.io/example-org/scheduler"}, nil, d, quiet)
	if st := u.Status(); st.State != update.Running || st.Target != "bbb2222" {
		t.Fatalf("status %+v", st)
	}
	write("logs", "updating scheduler in /srv/sched\nupdated scheduler to ghcr.io/example-org/scheduler:bbb2222\n")
	write("helper", helperRecord(false, 0))
	write("done", "")
	deadline := time.Now().Add(10 * time.Second)
	for u.Status().State == update.Running && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := u.Status(); st.State != update.Current || st.Message != "updated to bbb2222" {
		t.Fatalf("status %+v", st)
	}
}

// A scheduler that Docker Compose did not start has no update and no record of one.
func TestNoRecordOutsideOfCompose(t *testing.T) {
	d, dir, calls := updateDocker(t)
	if err := os.WriteFile(filepath.Join(dir, "self"), []byte(`[{"Id":"0123","Image":"sha256:feed","Config":{"Image":"x","Labels":{}},"Mounts":[]}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUpdater(context.Background(), &config.Update{}, nil, d, quiet)
	if st := u.Status(); st.State != "" || strings.Contains(calls(), "sched-update") {
		t.Fatalf("status %+v, calls:\n%s", st, calls())
	}
}
