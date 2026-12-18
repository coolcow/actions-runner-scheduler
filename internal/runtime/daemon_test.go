package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

// dockerClass is a class whose runners have a Docker daemon of their own, with the defaults
// filled in as Parse does.
func dockerClass(t *testing.T, mode string) config.Class {
	t.Helper()
	h, err := config.Parse([]byte(`{"name": "build-1", "classes": [{"name": "img", "repo": "https://github.com/example-org/web",
	  "labels": ["img"], "weight": 2, "memoryMB": 4096,
	  "runner": {"image": "runner:local", "command": ["/run.sh"], "docker": {"mode": "` + mode + `"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return h.Classes[0]
}

func TestTheRunnerJoinsTheNetworkOfItsDaemon(t *testing.T) {
	c := dockerClass(t, "rootless")
	joined := strings.Join(RunArgs(c, "img-build-1-ab12"), " ")
	for _, want := range []string{"--network container:img-build-1-ab12-docker", "-e DOCKER_HOST=tcp://127.0.0.1:2375",
		// weight and memoryMB cover both: the daemon has half by default, the runner the rest.
		"--memory 2048m --memory-swap 2048m", "--cpus 1 ", "-e RUNNER_CPUS=1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
}

func TestARootlessDaemonIsNotPrivileged(t *testing.T) {
	args := DaemonArgs(dockerClass(t, ""), "img-build-1-ab12", Owner{})
	joined := strings.Join(args, " ")
	if slices.Contains(args, "--privileged") {
		t.Fatalf("rootless daemon privileged: %s", joined)
	}
	for _, want := range []string{"run -d --rm --name img-build-1-ab12-docker", "--label " + DaemonLabel + "=img-build-1-ab12",
		"--pids-limit 8192", "--cpus 1 ", "--user rootless", "--memory 2048m --memory-swap 2048m", "--device /dev/net/tun",
		"--security-opt seccomp=unconfined", "DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS=-p 127.0.0.1:2375:2375/tcp",
		// Only the runner in the same network reaches the daemon and what jobs publish.
		"docker:dind-rootless dockerd --host=tcp://127.0.0.1:2375 --tls=false --ip=127.0.0.1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "0.0.0.0") {
		t.Errorf("daemon listens beyond the loopback address: %s", joined)
	}
}

func TestAPrivilegedDaemonRunsDockersRootImage(t *testing.T) {
	joined := strings.Join(DaemonArgs(dockerClass(t, "privileged"), "n", Owner{}), " ")
	if !strings.Contains(joined, "--privileged") || !strings.Contains(joined, " docker:dind dockerd ") || strings.Contains(joined, "seccomp") || strings.Contains(joined, "--user") {
		t.Fatal(joined)
	}
}

func TestStartCreatesTheRunnerBeforeItsDaemonAndWaitsForIt(t *testing.T) {
	d, dir, calls := fakeDocker(t, `case "$1" in
  create) printf %s "$ACTIONS_RUNNER_INPUT_JITCONFIG" > "$DIR/jit";;
  exec) [ -f "$DIR/up" ] || { touch "$DIR/up"; exit 1; };;
esac`)
	if err := d.Start(context.Background(), dockerClass(t, ""), "img-1", "s3cret-jit"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "jit")); string(got) != "s3cret-jit" {
		t.Fatalf("the JIT config reached docker create as %q", got)
	}
	var verbs []string
	for _, c := range calls() {
		if strings.Contains(c, "s3cret-jit") {
			t.Fatalf("JIT config in the argument list: %s", c)
		}
		verbs = append(verbs, strings.Fields(c)[0])
	}
	if !slices.Equal(verbs, []string{"create", "inspect", "run", "exec", "exec", "start"}) {
		t.Fatalf("calls %v", calls())
	}
	if c := calls()[5]; c != "start img-1" {
		t.Fatalf("last call %q", c)
	}
}

func TestADaemonThatDoesNotAnswerFailsTheStartAndLeavesNothing(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$1" in
  exec) exit 1;;
  logs) echo "rootlesskit: error: setting up tap tap0";;
esac`)
	defer func(was time.Duration) { DaemonReady = was }(DaemonReady)
	DaemonReady = time.Second
	err := d.Start(context.Background(), dockerClass(t, ""), "img-1", "jit")
	if err == nil || !strings.Contains(err.Error(), "tap0") {
		t.Fatalf("err = %v", err)
	}
	all := strings.Join(calls(), "\n")
	for _, want := range []string{"rm -f -v img-1-docker", "rm -f -v img-1"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "start img-1") {
		t.Error("runner started without a daemon")
	}
}

func TestRemoveTakesTheDaemonAndItsVolumesAlong(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$*" in *-docker|*-net) echo "Error response from daemon: No such container: x" >&2; exit 1;; esac`)
	if err := d.Remove(context.Background(), "check-1"); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !slices.Equal(got, []string{"rm -f -v check-1", "rm -f -v check-1-docker", "rm -f check-1-net",
		"volume rm -f check-1-work check-1-externals"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestOnlyDaemonsWithoutTheirRunnerAreRemoved(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$*" in
  "ps -a --filter label=`+DaemonLabel+`"*) echo "a-docker a"; echo "b-docker b"; echo "c-docker c";;
  "ps -a --format"*) echo "a"; echo "a-docker"; echo "b"; echo "b-docker"; echo "c-docker"; echo "other";;
esac`)
	removed, err := d.RemoveOrphanDaemons(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"c-docker"}) {
		t.Fatalf("removed %v; calls %v", removed, calls())
	}
	if last := calls()[len(calls())-1]; last != "rm -f -v c-docker" {
		t.Fatalf("last call %q", last)
	}
}

func TestDaemonsCountWithTheirClassNotAsExternalLoad(t *testing.T) {
	d, _, _ := fakeDocker(t, `case "$*" in
  *label=arsch.class*) echo "img-1 img";;
  *label=`+DaemonLabel+`*) echo "img-1-docker";;
  stats*) printf 'img-1\t50%%\t1GiB / 2GiB\nimg-1-docker\t150%%\t2GiB / 2GiB\ndb\t10%%\t512MiB / 31GiB\n';;
esac`)
	cpu, mem, err := d.External(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cpu != 10 || mem != 512 {
		t.Fatalf("external %v%% %d MB", cpu, mem)
	}
}

func TestTheDaemonPullsThroughTheNodesImageCache(t *testing.T) {
	d, _, calls := fakeDocker(t, ``)
	d.Mirror = &DefaultMirror
	if err := d.Start(context.Background(), dockerClass(t, ""), "img-1", "jit"); err != nil {
		t.Fatal(err)
	}
	run := calls()[2] // after the runner's user (inspect)
	// A class without actionsCache gets the image cache's own network, not the Actions cache's.
	for _, want := range []string{"run -d --network arsch-images --rm --name img-1-docker",
		"dockerd --host=tcp://127.0.0.1:2375 --tls=false --ip=127.0.0.1 --registry-mirror=http://arsch-images:8097"} {
		if !strings.Contains(run, want) {
			t.Errorf("missing %q in %s", want, run)
		}
	}
	// With the Actions cache, the daemon joins its network once and finds the mirror there.
	d.Cache = &DefaultCache
	c := dockerClass(t, "")
	c.ActionsCache = true
	if err := d.Start(context.Background(), c, "img-2", "jit"); err != nil {
		t.Fatal(err)
	}
	for _, call := range calls() {
		if strings.HasPrefix(call, "run ") && strings.Contains(call, "img-2-docker") &&
			(strings.Count(call, "--network") != 1 || !strings.Contains(call, "--network arsch-cache") || !strings.Contains(call, "--registry-mirror=http://arsch-cache:8097")) {
			t.Errorf("networks: %s", call)
		}
	}
	// A class with actionsCache on a node whose Actions cache is off gets the mirror's network.
	d.Cache = nil
	if err := d.Start(context.Background(), c, "img-3", "jit"); err != nil {
		t.Fatal(err)
	}
	if last := calls(); !strings.Contains(strings.Join(last, "\n"), "--network arsch-images --rm --name img-3-docker") {
		t.Errorf("calls %v", last)
	}
}
