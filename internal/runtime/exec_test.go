package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
)

// fakeDocker stands in for the docker CLI: a shell script that appends its arguments to a log
// (one call per line) and then runs body, which sees the arguments as "$@" and the directory of
// the test as $DIR. calls returns the logged calls.
func fakeDocker(t *testing.T, body string) (d Docker, dir string, calls func() []string) {
	t.Helper()
	dir = t.TempDir()
	bin := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nDIR='" + dir + "'\necho \"$*\" >> \"$DIR/calls\"\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return Docker{Binary: bin}, dir, func() []string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

var testClass = config.Class{Name: "check", Weight: 1, Runner: config.Runner{Image: "runner:local", Command: []string{"/run.sh"}}}

func TestStartHandsTheJitConfigOverInTheEnvironmentOnly(t *testing.T) {
	d, dir, calls := fakeDocker(t, `printf %s "$ACTIONS_RUNNER_INPUT_JITCONFIG" > "$DIR/jit"`)
	if err := d.Start(context.Background(), testClass, "check-build-1-ab12", "s3cret-jit"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "jit")); string(got) != "s3cret-jit" {
		t.Fatalf("the docker process got the JIT config %q in its environment", got)
	}
	call := calls()[0]
	if strings.Contains(call, "s3cret-jit") {
		t.Fatalf("JIT config in the argument list: %s", call)
	}
	for _, want := range []string{"run -d --rm --name check-build-1-ab12", "--pids-limit 8192", "-e ACTIONS_RUNNER_INPUT_JITCONFIG ", "--entrypoint /run.sh runner:local"} {
		if !strings.Contains(call, want) {
			t.Errorf("missing %q in %s", want, call)
		}
	}
}

func TestStartReportsWhyDockerRefused(t *testing.T) {
	d, _, _ := fakeDocker(t, `echo "Unable to find image 'runner:local' locally" >&2; echo "docker: Error response from daemon: pull access denied" >&2; exit 125`)
	err := d.Start(context.Background(), testClass, "n", "jit")
	if err == nil || !strings.Contains(err.Error(), "pull access denied") || !strings.Contains(err.Error(), "docker run n") {
		t.Fatalf("err = %v", err)
	}
}

func TestExtraArgsCanChangeThePidsLimit(t *testing.T) {
	c := testClass
	c.Runner.ExtraArgs = []string{"--pids-limit", "-1"}
	args := RunArgs(c, "n")
	first, last := slices.Index(args, "--pids-limit"), 0
	for i, a := range args {
		if a == "--pids-limit" {
			last = i
		}
	}
	if first < 0 || args[first+1] != "8192" || args[last+1] != "-1" || first == last {
		t.Fatalf("want the default first and the class's own limit after it (the last one wins): %v", args)
	}
}

func TestRunningListsTheContainersOfAllLabels(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$*" in
  *label=actions-runner-scheduler.class*) echo "check-build-1-ab12 check"; echo "e2e-build-1-cd34 e2e";;
  *label=self-hosted-runner-scheduler.class*) echo "check-build-1-old2 check";;
  *label=runner-manager.class*) echo "check-build-1-old1 check";;
esac`)
	got, err := d.Running(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got["check"], []string{"check-build-1-ab12", "check-build-1-old2", "check-build-1-old1"}) || !slices.Equal(got["e2e"], []string{"e2e-build-1-cd34"}) {
		t.Fatalf("running = %v", got)
	}
	if len(calls()) != 3 || !strings.HasPrefix(calls()[0], "ps --filter label=") {
		t.Fatalf("calls %v", calls())
	}
}

func TestRunningFailsWhenDockerDoes(t *testing.T) {
	d, _, _ := fakeDocker(t, `echo "Cannot connect to the Docker daemon" >&2; exit 1`)
	if _, err := d.Running(context.Background()); err == nil {
		t.Fatal("no error although docker ps failed")
	}
}

func TestRemoveForcesAndAcceptsAContainerThatIsGone(t *testing.T) {
	d, _, calls := fakeDocker(t, `echo "Error response from daemon: No such container: gone" >&2; exit 1`)
	if err := d.Remove(context.Background(), "gone"); err != nil {
		t.Fatalf("a container that is already gone is no error: %v", err)
	}
	if calls()[0] != "rm -f gone" {
		t.Fatalf("calls %v", calls())
	}
	d, _, _ = fakeDocker(t, `echo "permission denied" >&2; exit 1`)
	if err := d.Remove(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveCreatedTakesOnlyContainersThatNeverRan(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$1 $*" in
  "ps "*label=actions-runner-scheduler.class*) echo "check-build-1-half";;
esac`)
	got, err := d.RemoveCreated(context.Background())
	if err != nil || !slices.Equal(got, []string{"check-build-1-half"}) {
		t.Fatalf("removed %v, %v", got, err)
	}
	c := calls()
	if !strings.Contains(c[0], "ps -a --filter status=created") || c[len(c)-1] != "rm check-build-1-half" {
		t.Fatalf("calls %v: created containers only, and removed without -f", c)
	}
	// Nothing left over: no rm at all.
	d, _, calls = fakeDocker(t, ``)
	if got, err := d.RemoveCreated(context.Background()); err != nil || got != nil || len(calls()) != 3 {
		t.Fatalf("removed %v, %v, calls %v", got, err, calls())
	}
}

func TestUsageReadsStatsAndTheCgroupFiles(t *testing.T) {
	d, _, _ := fakeDocker(t, `case "$1" in
  stats) printf 'check-build-1-ab12\t150.5%%\t1GiB / 2GiB\n';;
  exec) case "$*" in
      *memory.events) printf 'low 0\nhigh 0\nmax 7\n';;
      *cpu.max) echo "200000 100000";;
    esac;;
esac`)
	got, err := d.Usage(context.Background(), []string{"check-build-1-ab12"})
	if err != nil {
		t.Fatal(err)
	}
	want := Usage{CPUPercent: 150.5, MemoryMB: 1024, MemoryLimitMB: 2048, MemoryMaxEvents: 7, CPUs: 2}
	if got["check-build-1-ab12"] != want {
		t.Fatalf("usage %+v, want %+v", got["check-build-1-ab12"], want)
	}
	if u, err := d.Usage(context.Background(), nil); err != nil || len(u) != 0 {
		t.Fatalf("no containers: %v, %v", u, err)
	}
}

func TestExternalLeavesOutTheRunnersAndIgnoredContainers(t *testing.T) {
	d, _, _ := fakeDocker(t, `case "$1" in
  ps) case "$*" in *label=actions-runner-scheduler.class*) echo "check-build-1-ab12 check";; esac;;
  stats) printf 'check-build-1-ab12\t300%%\t2GiB / 8GiB\ndb\t120%%\t1GiB / 8GiB\nproxy\t10%%\t512MiB / 8GiB\n';;
esac`)
	cpu, mem, err := d.External(context.Background(), func(n string) bool { return n == "proxy" })
	if err != nil || cpu != 120 || mem != 1024 {
		t.Fatalf("external = %v %% / %d MB, %v", cpu, mem, err)
	}
}

func TestADockerCallThatHangsEndsWithItsContext(t *testing.T) {
	d, _, _ := fakeDocker(t, `exec sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := d.Running(ctx); err == nil {
		t.Fatal("no error from a docker ps that never answers")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the call hung for %v", took)
	}
}

func TestFindSelfReadsTheInspectOutput(t *testing.T) {
	d, dir, calls := fakeDocker(t, `cat "$DIR/inspect.json"`)
	if err := os.WriteFile(filepath.Join(dir, "inspect.json"), []byte(inspected), 0o644); err != nil {
		t.Fatal(err)
	}
	self, err := d.FindSelf(context.Background())
	if err != nil || self.Service != "scheduler" || self.Project != "actions-runner-scheduler" {
		t.Fatalf("self %+v, %v", self, err)
	}
	if !strings.HasPrefix(calls()[0], "inspect --type container ") {
		t.Fatalf("calls %v", calls())
	}
}
