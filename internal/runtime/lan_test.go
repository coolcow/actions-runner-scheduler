package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/config"
)

// lanClass is a class whose runners are kept out of the LAN; docker adds a rootless daemon.
func lanClass(t *testing.T, docker bool, cache bool) config.Class {
	t.Helper()
	d := ""
	if docker {
		d = `, "docker": {"mode": "rootless"}`
	}
	h, err := config.Parse([]byte(`{"name": "build-1", "classes": [{"name": "deps", "repo": "https://github.com/example-org/web",
	  "labels": ["deps"], "weight": 2, "memoryMB": 4096, "actionsCache": ` + map[bool]string{true: "true", false: "false"}[cache] + `,
	  "runner": {"image": "runner:local", "command": ["/run.sh"], "hardening": {"lan": false, "lanAllow": ["192.168.1.5"]}` + d + `}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return h.Classes[0]
}

func verbsOf(calls []string) []string {
	var v []string
	for _, c := range calls {
		f := strings.Fields(c)
		v = append(v, f[0])
	}
	return v
}

func find(calls []string, part string) string {
	for _, c := range calls {
		if strings.Contains(c, part) {
			return c
		}
	}
	return ""
}

func TestARunnerWithoutLANStartsInItsHoldersNamespace(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$*" in "network inspect"*) exit 1;; esac`)
	d.SelfImage = "sha256:self"
	defer func(was func() bool) { KernelIPv6 = was }(KernelIPv6)
	KernelIPv6 = func() bool { return true }
	if err := d.Start(context.Background(), lanClass(t, false, false), "deps-1", "jit"); err != nil {
		t.Fatal(err)
	}
	all := calls()
	if got := strings.Join(verbsOf(all), " "); got != "create network network run run start" {
		t.Fatalf("calls %v", all)
	}
	if c := all[0]; !strings.Contains(c, "--network container:deps-1-net") || strings.Count(c, "--network") != 1 {
		t.Errorf("runner: %s", c)
	}
	if c := all[2]; !strings.Contains(c, "network create --label arsch.network=arsch-internet arsch-internet") {
		t.Errorf("network: %s", c)
	}
	holder := all[3]
	for _, want := range []string{"run -d --rm --name deps-1-net", "--label " + DaemonLabel + "=deps-1", "--network arsch-internet",
		"--sysctl net.ipv6.conf.all.disable_ipv6=1 --sysctl net.ipv6.conf.default.disable_ipv6=1", "--cap-drop ALL", "--read-only", "--entrypoint " + Binary + " sha256:self -hold"} {
		if !strings.Contains(holder, want) {
			t.Errorf("missing %q in holder %s", want, holder)
		}
	}
	if strings.Contains(holder, "NET_ADMIN") {
		t.Errorf("the holder keeps NET_ADMIN: %s", holder)
	}
	block := all[4]
	for _, want := range []string{"run --rm --network container:deps-1-net", "--cap-drop ALL --cap-add NET_ADMIN",
		"sha256:self -block-lan -lan-allow 192.168.1.5"} {
		if !strings.Contains(block, want) {
			t.Errorf("missing %q in helper %s", want, block)
		}
	}
	if all[5] != "start deps-1" {
		t.Errorf("last %q", all[5])
	}
	if c := all[0]; strings.Contains(c, "NET_ADMIN") {
		t.Errorf("runner with NET_ADMIN: %s", c)
	}
}

func TestARunnerWithoutLANReachesTheCacheThroughItsHolder(t *testing.T) {
	d, _, calls := fakeDocker(t, ``)
	d.SelfImage, d.Cache, d.Mirror = "img", &DefaultCache, &DefaultMirror
	if err := d.Start(context.Background(), lanClass(t, true, true), "deps-2", "jit"); err != nil {
		t.Fatal(err)
	}
	all := calls()
	if got := strings.Join(verbsOf(all), " "); got != "create run run inspect run exec start" {
		t.Fatalf("calls %v", all)
	}
	runner := all[0]
	for _, want := range []string{"--network container:deps-2-net", "-e DOCKER_HOST=tcp://127.0.0.1:2375", "ACTIONS_RESULTS_URL=http://arsch-cache:8096/"} {
		if !strings.Contains(runner, want) {
			t.Errorf("missing %q in runner %s", want, runner)
		}
	}
	if strings.Count(runner, "--network") != 1 {
		t.Errorf("runner networks: %s", runner)
	}
	if h := find(all, "--name deps-2-net"); !strings.Contains(h, "--network arsch-cache") {
		t.Errorf("holder: %s", h)
	}
	if b := find(all, "-block-lan"); !strings.HasSuffix(b, "-lan-allow arsch-cache,192.168.1.5") {
		t.Errorf("helper: %s", b)
	}
	daemon := find(all, "--name deps-2-docker")
	if strings.Count(daemon, "--network") != 1 || !strings.Contains(daemon, "--network container:deps-2-net") ||
		!strings.Contains(daemon, "--registry-mirror=http://arsch-cache:8097") {
		t.Errorf("daemon: %s", daemon)
	}
}

func TestABlockThatFailsLeavesNothingAndStartsNothing(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$*" in *-block-lan*) echo "arsch -block-lan: 192.168.0.1 is still reachable" >&2; exit 1;; esac`)
	d.SelfImage = "img"
	err := d.Start(context.Background(), lanClass(t, false, false), "deps-3", "jit")
	if err == nil || !strings.Contains(err.Error(), "still reachable") {
		t.Fatalf("err = %v", err)
	}
	all := strings.Join(calls(), "\n")
	if strings.Contains(all, "start deps-3") {
		t.Error("runner started without its block")
	}
	for _, want := range []string{"rm -f -v deps-3", "rm -f deps-3-net"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
}

func TestNoIPv6SysctlWhereTheKernelHasNone(t *testing.T) {
	if a := strings.Join(HolderArgs("img", "n", "r", false), " "); strings.Contains(a, "ipv6") {
		t.Fatal(a)
	}
}
