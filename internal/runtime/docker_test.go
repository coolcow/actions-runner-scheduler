package runtime

import (
	"slices"
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/config"
)

func TestRunArgsKeepTheJitConfigOutOfTheArguments(t *testing.T) {
	c := config.Class{Name: "e2e", Weight: 4, Runner: config.Runner{
		Image: "runner:local", Command: []string{"/actions-runner/run.sh"},
		Env: map[string]string{"B": "2", "A": "1"}, Volumes: []string{"/var/run/docker.sock:/var/run/docker.sock"},
		Devices: []string{"/dev/dri"}, Memory: "4g",
	}}
	args := RunArgs(c, "e2e-main-1a2b3c4d")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--cpus 4", "--label " + Label + "=e2e", "-e ACTIONS_RUNNER_INPUT_JITCONFIG -e", "-e RUNNER_CPUS=4",
		"--memory 4g --memory-swap 4g", "-e A=1 -e B=2", "--device /dev/dri",
		"--entrypoint /actions-runner/run.sh runner:local",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "ACTIONS_RUNNER_INPUT_JITCONFIG=") }) {
		t.Error("JIT config value in the argument list")
	}
}

func TestExplicitCPUsOverrideTheWeight(t *testing.T) {
	c := config.Class{Name: "docs", Weight: 2, Runner: config.Runner{Image: "i", Command: []string{"/run.sh", "--once"}, CPUs: 1.5}}
	joined := strings.Join(RunArgs(c, "n"), " ")
	if !strings.Contains(joined, "--cpus 1.5") || !strings.HasSuffix(joined, "--entrypoint /run.sh i --once") {
		t.Fatal(joined)
	}
}

func TestMemoryDefaultsToTheClassMemory(t *testing.T) {
	c := config.Class{Name: "c", Weight: 1, MemoryMB: 3072, Runner: config.Runner{Image: "i", Command: []string{"/r"}}}
	if joined := strings.Join(RunArgs(c, "n"), " "); !strings.Contains(joined, "--memory 3072m --memory-swap 3072m") {
		t.Fatal(joined)
	}
}

func TestNvidiaGPUs(t *testing.T) {
	c := config.Class{Name: "g", Weight: 1, Runner: config.Runner{Image: "i", Command: []string{"/r"}, GPUs: "all"}}
	if joined := strings.Join(RunArgs(c, "n"), " "); !strings.Contains(joined, "--gpus all") {
		t.Fatal(joined)
	}
}

func TestParseStatsSkipsRunners(t *testing.T) {
	out := "db\t150.5%\t1.5GiB / 31GiB\n" +
		"check-main-ab12\t390%\t3GiB / 31GiB\n" +
		"web\t0.25%\t512MiB / 31GiB\n" +
		"tiny\t0.00%\t2048KiB / 31GiB\n" +
		"broken\tnope\n"
	cpu, mem := ParseStats(out, func(n string) bool { return n == "check-main-ab12" })
	if cpu != 150.75 || mem != 1536+512+2 {
		t.Fatalf("cpu %v mem %v", cpu, mem)
	}
}

func TestParseUsage(t *testing.T) {
	u := ParseUsage("gpu-smoke-main-1\t187.5%\t1.49GiB / 1.5GiB\nbroken line\nlint-x\t3%\t200MiB / 2GiB\n")
	s := u["gpu-smoke-main-1"]
	if s.CPUPercent != 187.5 || s.MemoryMB != 1526 || s.MemoryLimitMB != 1536 {
		t.Fatalf("smoke = %+v", s)
	}
	if r := u["lint-x"]; r.MemoryMB != 200 || r.MemoryLimitMB != 2048 || len(u) != 2 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestParseMaxEvents(t *testing.T) {
	if n := ParseMaxEvents("low 0\nhigh 0\nmax 11048\noom 0\noom_kill 0\n"); n != 11048 {
		t.Fatalf("max = %d", n)
	}
	if n := ParseMaxEvents("cat: no such file\n"); n != -1 {
		t.Fatalf("missing = %d", n)
	}
}

func TestParseOOMKills(t *testing.T) {
	if n := ParseOOMKills("low 0\nhigh 0\nmax 11048\noom 3\noom_kill 2\n"); n != 2 {
		t.Fatalf("oom_kill = %d", n)
	}
	if n := ParseOOMKills("max 1\n"); n != -1 {
		t.Fatalf("missing = %d", n)
	}
}

func TestParseCPUMax(t *testing.T) {
	for in, want := range map[string]float64{"300000 100000\n": 3, "max 100000": 0, "": 0, "50000 100000": 0.5} {
		if got := ParseCPUMax(in); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestBurstUsesSharesInsteadOfAQuota(t *testing.T) {
	c := config.Class{Name: "e2e", Weight: 4, Runner: config.Runner{Image: "i", Command: []string{"/run.sh"}, Burst: true}}
	joined := strings.Join(RunArgs(c, "n"), " ")
	if strings.Contains(joined, "--cpus") || !strings.Contains(joined, "--cpu-shares 4096") || !strings.Contains(joined, "-e RUNNER_CPUS=4") {
		t.Fatal(joined)
	}
}
