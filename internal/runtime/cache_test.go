package runtime

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func utf16le(s string) []byte {
	var b []byte
	for _, c := range []byte(s) {
		b = append(b, c, 0)
	}
	return b
}

func TestWithCacheStartsTheRunnerThroughThePatch(t *testing.T) {
	c := testClass
	c.ActionsCache = true
	c.Runner.Command = []string{"/home/runner/run.sh", "--once"}
	args := WithCache(RunArgs(c, "n"), c, DefaultCache)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--network arsch-cache", "-e ACTIONS_RESULTS_URL=http://arsch-cache:8096/", "--entrypoint /bin/sh runner:local -c "} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	if !slices.Equal(args[len(args)-2:], []string{"/home/runner/run.sh", "--once"}) {
		t.Errorf("the runner's command must come last: %v", args)
	}
	// Everything before the entrypoint stays as RunArgs made it.
	plain := RunArgs(c, "n")
	if !slices.Equal(args[:len(plain)-4], plain[:len(plain)-4]) {
		t.Errorf("limits and hardening changed:\n%v\n%v", plain, args)
	}

	// A class with its own network could not reach the cache: it stays as it is.
	c.Runner.ExtraArgs = []string{"--network=host"}
	if got := WithCache(RunArgs(c, "n"), c, DefaultCache); !slices.Equal(got, RunArgs(c, "n")) {
		t.Errorf("a class with its own network changed: %v", got)
	}
}

func TestThePatchKeepsTheResultsURLAndStartsTheRunner(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	dll := filepath.Join(dir, "bin", "Runner.Worker.dll")
	orig := append(append([]byte("MZ\x00\n\xff"), utf16le("ACTIONS_RESULTS_URL")...), append([]byte("\n\x01"), utf16le("ACTIONS_RESULTS_URL")...)...)
	if err := os.WriteFile(dll, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(run, []byte("#!/bin/sh\necho started \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sh, "-c", cacheScript(), run, "a", "b c").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if string(out) != "started a b c\n" {
		t.Fatalf("output %q", out)
	}
	got, _ := os.ReadFile(dll)
	want := bytes.ReplaceAll(orig, utf16le("ACTIONS_RESULTS_URL"), utf16le("ACTIONS_RESULTS_ORL"))
	if !bytes.Equal(got, want) || len(got) != len(orig) {
		t.Fatalf("patched binary\n%q\nwant\n%q", got, want)
	}

	// Without a runner binary to patch the runner starts anyway and says why.
	if err := os.Remove(dll); err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command(sh, "-c", cacheScript(), run).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "not patched") || !strings.Contains(string(out), "started") {
		t.Fatalf("unpatchable runner: %v %s", err, out)
	}
}

func TestStartUsesTheCacheOnlyForClassesThatAsk(t *testing.T) {
	d, _, calls := fakeDocker(t, "")
	d.Cache = &DefaultCache
	if err := d.Start(context.Background(), testClass, "plain", "jit"); err != nil {
		t.Fatal(err)
	}
	c := testClass
	c.ActionsCache = true
	if err := d.Start(context.Background(), c, "cached", "jit"); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if strings.Contains(got[0], "arsch-cache") || !strings.Contains(got[1], "--network arsch-cache") {
		t.Fatalf("calls %v", got)
	}
}

func TestSetUpCacheCreatesTheNetworkOnce(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$1 $2 $3" in
  "network inspect --format") echo "172.30.0.0/16 172.30.0.1";;
  "network inspect "*) [ -f "$DIR/net" ] || exit 1;;
  "network create"*) touch "$DIR/net";;
  inspect*) echo 172.30.0.2;;
esac`)
	for range 2 {
		n, err := d.SetUpCache(context.Background(), DefaultCache)
		if err != nil || n.IP != "172.30.0.2" || n.Subnet.String() != "172.30.0.0/16" || n.Gateway.String() != "172.30.0.1" {
			t.Fatal(n, err)
		}
	}
	host, _ := os.Hostname()
	ins := `inspect --type container --format {{with index .NetworkSettings.Networks "arsch-cache"}}{{.IPAddress}}{{end}} ` + host
	sub := `network inspect --format {{range .IPAM.Config}}{{.Subnet}} {{.Gateway}};{{end}} arsch-cache`
	want := []string{"network inspect arsch-cache", "network create --label arsch.cache=network arsch-cache",
		"network connect --alias arsch-cache arsch-cache " + host, ins, sub,
		"network inspect arsch-cache", "network connect --alias arsch-cache arsch-cache " + host, ins, sub}
	if got := calls(); !slices.Equal(got, want) {
		t.Fatalf("calls\n%v\nwant\n%v", got, want)
	}
}

func TestOnlyContainersOnTheCacheNetworkAreRunners(t *testing.T) {
	_, sub, _ := net.ParseCIDR("172.30.0.0/16")
	n := CacheNet{IP: "172.30.0.2", Subnet: sub, Gateway: net.ParseIP("172.30.0.1")}
	for ip, want := range map[string]bool{"172.30.0.5": true, "172.30.0.1": false, "192.168.1.20": false, "127.0.0.1": false} {
		if got := n.FromRunner(net.ParseIP(ip)); got != want {
			t.Errorf("%s: %v, want %v", ip, got, want)
		}
	}
	if !(CacheNet{IP: "172.30.0.2"}).FromRunner(net.ParseIP("172.30.0.1")) {
		t.Error("without a known subnet everything on the cache's address counts as a runner")
	}
}

func TestAClassWithItsOwnDaemonReachesTheCacheThroughTheDaemon(t *testing.T) {
	d, _, calls := fakeDocker(t, "")
	d.Cache = &DefaultCache
	c := dockerClass(t, "rootless")
	c.ActionsCache = true
	if err := d.Start(context.Background(), c, "img-1", "jit"); err != nil {
		t.Fatal(err)
	}
	got := calls()
	runner, daemon := got[0], got[2] // after the runner's user (inspect)
	if strings.Contains(runner, "--network arsch-cache") || !strings.Contains(runner, "--network container:img-1-docker") ||
		!strings.Contains(runner, "ACTIONS_RESULTS_URL=http://arsch-cache:8096/") || !strings.Contains(runner, "--entrypoint /bin/sh") {
		t.Fatalf("runner %q", runner)
	}
	if !strings.HasPrefix(daemon, "run -d --network arsch-cache ") {
		t.Fatalf("daemon %q", daemon)
	}
}
