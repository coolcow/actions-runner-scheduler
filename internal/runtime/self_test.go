package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const inspected = `[{"Id":"0123456789abcdef","Image":"sha256:feed",
 "Config":{"Image":"actions-runner-scheduler:local","Labels":{
  "com.docker.compose.project":"actions-runner-scheduler",
  "com.docker.compose.project.working_dir":"/srv/scheduler",
  "com.docker.compose.project.config_files":"/srv/scheduler/compose.yml",
  "com.docker.compose.service":"scheduler"}},
 "Mounts":[{"Source":"/var/run/docker.sock","Destination":"/var/run/docker.sock"},
  {"Source":"/srv/scheduler/host.json","Destination":"/etc/actions-runner-scheduler/host.json"}]}]`

func TestParseSelfReadsTheComposeLabels(t *testing.T) {
	s, err := ParseSelf([]byte(inspected))
	if err != nil {
		t.Fatal(err)
	}
	if s.Project != "actions-runner-scheduler" || s.Dir != "/srv/scheduler" || s.Service != "scheduler" ||
		!slices.Equal(s.Files, []string{"/srv/scheduler/compose.yml"}) || s.Image != "sha256:feed" ||
		s.ImageName != "actions-runner-scheduler:local" || s.Socket != "/var/run/docker.sock" {
		t.Fatalf("%+v", s)
	}
	if _, err := ParseSelf([]byte(strings.ReplaceAll(inspected, "com.docker.compose.service", "x"))); err == nil {
		t.Fatal("container without compose accepted")
	}
	if _, err := ParseSelf([]byte(strings.ReplaceAll(inspected, `"/srv/scheduler/compose.yml"`, `"/etc/compose.yml"`))); err == nil {
		t.Fatal("compose file outside the project accepted")
	}
}

func TestUpdateArgsKeepTheTokenOutOfTheArguments(t *testing.T) {
	s, _ := ParseSelf([]byte(inspected))
	args := UpdateArgs(s, "RUNNER_SCHEDULER_UPDATE_TOKEN", "abc1234", "r1", []string{"-image", "ghcr.io/example-org/s:abc1234"})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"run --sig-proxy=false --name actions-runner-scheduler-update",
		"--label actions-runner-scheduler.update=actions-runner-scheduler",
		"--label actions-runner-scheduler.update.target=abc1234",
		"--label actions-runner-scheduler.update.request=r1",
		"-v /var/run/docker.sock:/var/run/docker.sock", "-v /srv/scheduler:/srv/scheduler", "-w /srv/scheduler",
		"-e RUNNER_SCHEDULER_UPDATE_TOKEN --entrypoint " + Binary + " sha256:feed update -image ghcr.io/example-org/s:abc1234",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "RUNNER_SCHEDULER_UPDATE_TOKEN=") }) {
		t.Error("token in the argument list")
	}
	// The container stays when it ends: it is the record of the update.
	if slices.Contains(args, "--rm") {
		t.Error("the helper container would remove itself")
	}
	if auto := strings.Join(UpdateArgs(s, "T", "abc1234", "", nil), " "); strings.Contains(auto, "update.request") {
		t.Errorf("a label for a request that was not made: %s", auto)
	}
}

const helperInspected = `[{"State":{"Status":"exited","Running":false,"ExitCode":1,"FinishedAt":"2026-11-09T12:00:30.5Z"},
 "Config":{"Labels":{"actions-runner-scheduler.update":"sched",
  "actions-runner-scheduler.update.target":"abc1234","actions-runner-scheduler.update.request":"r1"}}}]`

func TestParseUpdateRecord(t *testing.T) {
	rec, err := ParseUpdateRecord([]byte(helperInspected), "sched")
	if err != nil || rec == nil {
		t.Fatal(rec, err)
	}
	if rec.Target != "abc1234" || rec.Request != "r1" || rec.Running || rec.ExitCode != 1 ||
		!rec.Finished.Equal(time.Date(2026, 11, 9, 12, 0, 30, 500e6, time.UTC)) {
		t.Fatalf("%+v", rec)
	}
	// A helper that still works has no end yet.
	running := strings.NewReplacer(`"Running":false`, `"Running":true`, `"exited"`, `"running"`, `"ExitCode":1`, `"ExitCode":0`,
		"2026-11-09T12:00:30.5Z", "0001-01-01T00:00:00Z").Replace(helperInspected)
	if rec, err := ParseUpdateRecord([]byte(running), "sched"); err != nil || rec == nil || !rec.Running {
		t.Fatal(rec, err)
	}
	// The helper of the update to the renamed version was started by the version before it.
	legacy := strings.ReplaceAll(helperInspected, "actions-runner-scheduler.update", "self-hosted-runner-scheduler.update")
	if rec, err := ParseUpdateRecord([]byte(legacy), "sched"); err != nil || rec == nil || rec.Target != "abc1234" || rec.Request != "r1" {
		t.Fatal(rec, err)
	}
	// A container of that name that is not the helper of this project is no record.
	for _, other := range []string{
		strings.Replace(helperInspected, `"actions-runner-scheduler.update":"sched"`, `"actions-runner-scheduler.update":"other"`, 1),
		`[{"State":{"Running":false},"Config":{"Labels":null}}]`,
	} {
		if rec, err := ParseUpdateRecord([]byte(other), "sched"); err != nil || rec != nil {
			t.Errorf("%s: %+v, %v", other, rec, err)
		}
	}
	if _, err := ParseUpdateRecord([]byte(`[]`), "sched"); err == nil {
		t.Error("an empty answer accepted")
	}
}

func TestLastUpdateReadsTheHelperContainer(t *testing.T) {
	d, dir, calls := fakeDocker(t, `case "$1" in
  inspect) cat "$DIR/inspect";;
  logs) echo "updating scheduler"; echo "the new scheduler did not stay up: the host is back on the previous version" >&2;;
esac`)
	if err := os.WriteFile(filepath.Join(dir, "inspect"), []byte(helperInspected), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := d.LastUpdate(context.Background(), "sched")
	if err != nil || rec == nil {
		t.Fatal(rec, err)
	}
	if rec.Target != "abc1234" || rec.ExitCode != 1 || rec.LastLine != "the new scheduler did not stay up: the host is back on the previous version" {
		t.Fatalf("%+v", rec)
	}
	if got := calls(); !slices.Equal(got, []string{"inspect --type container sched-update", "logs --tail 20 sched-update"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestLastUpdateWithoutARecord(t *testing.T) {
	d, _, _ := fakeDocker(t, `echo "Error response from daemon: No such container: sched-update" >&2; exit 1`)
	if rec, err := d.LastUpdate(context.Background(), "sched"); err != nil || rec != nil {
		t.Fatalf("no helper container: %+v, %v", rec, err)
	}
	d, _, _ = fakeDocker(t, `echo "Cannot connect to the Docker daemon" >&2; exit 1`)
	if _, err := d.LastUpdate(context.Background(), "sched"); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunUpdateRemovesTheLastRecordFirst(t *testing.T) {
	d, dir, calls := fakeDocker(t, `if [ "$1" = run ]; then printf %s "$RUNNER_SCHEDULER_UPDATE_TOKEN" > "$DIR/token"; fi`)
	s, _ := ParseSelf([]byte(inspected))
	if err := d.RunUpdate(context.Background(), s, "RUNNER_SCHEDULER_UPDATE_TOKEN", "pull-secret", "abc1234", "r1", []string{"-image", "i:abc1234"}); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 2 || got[0] != "rm -f actions-runner-scheduler-update" || !strings.HasPrefix(got[1], "run --sig-proxy=false --name actions-runner-scheduler-update ") {
		t.Fatalf("calls %v", got)
	}
	if strings.Contains(strings.Join(got, "\n"), "pull-secret") {
		t.Fatal("the registry token is in the argument list")
	}
	if token, _ := os.ReadFile(filepath.Join(dir, "token")); string(token) != "pull-secret" {
		t.Fatalf("the helper got the token %q in its environment", token)
	}

	// What the helper said last is the reason of a failed update.
	d, _, _ = fakeDocker(t, `if [ "$1" = run ]; then echo "docker pull i:abc1234: exit status 1" >&2; exit 1; fi`)
	err := d.RunUpdate(context.Background(), s, "T", "", "abc1234", "", nil)
	if err == nil || !strings.Contains(err.Error(), "docker pull i:abc1234") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitUpdate(t *testing.T) {
	d, _, calls := fakeDocker(t, `echo 0`)
	if err := d.WaitUpdate(context.Background(), "sched"); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !slices.Equal(got, []string{"wait sched-update"}) {
		t.Fatalf("calls %v", got)
	}
	d, _, _ = fakeDocker(t, `echo "Error response from daemon: No such container: sched-update" >&2; exit 1`)
	if err := d.WaitUpdate(context.Background(), "sched"); err == nil {
		t.Fatal("a failed wait is not reported")
	}
}

func TestParseProjectServices(t *testing.T) {
	out := []byte(`[
 {"Image":"sha256:v1","Config":{"Image":"ghcr.io/example-org/view:main","Labels":{"com.docker.compose.service":"view","org.opencontainers.image.revision":"aaa1111full"}}},
 {"Image":"sha256:v1","Config":{"Image":"ghcr.io/example-org/view:main","Labels":{"com.docker.compose.service":"coordinator"}}},
 {"Image":"sha256:x","Config":{"Image":"ghcr.io/example-org/view:main","Labels":{"com.docker.compose.service":"view","com.docker.compose.oneoff":"True"}}},
 {"Image":"sha256:y","Config":{"Image":"busybox","Labels":{}}}
]`)
	got, err := ParseProjectServices(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []ServiceContainer{
		{Service: "coordinator", ImageName: "ghcr.io/example-org/view:main", Image: "sha256:v1"},
		{Service: "view", ImageName: "ghcr.io/example-org/view:main", Image: "sha256:v1", Revision: "aaa1111full"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}
