package config

import (
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/capacity"
)

func dockerHost(docker string, extra string) ([]byte, string) {
	return []byte(`{"name": "build-1", "classes": [{"name": "img", "repo": "https://github.com/example-org/web",
	  "labels": ["img"], "weight": 2, "memoryMB": 4096` + extra + `,
	  "runner": {"image": "runner:local", "command": ["/run.sh"], "docker": ` + docker + `}}]}`), "img"
}

func TestDockerDefaultsToRootlessWithHalfTheMemory(t *testing.T) {
	raw, _ := dockerHost(`{}`, "")
	h, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	d := h.Classes[0].Runner.Docker
	if d.Mode != DockerRootless || d.Image != "docker:dind-rootless" || d.MemoryMB != 2048 || d.CPUs != 1 {
		t.Fatalf("%+v", d)
	}
	if h.Classes[0].HostAccess() {
		t.Error("a rootless daemon of Docker's own image is host access")
	}
	if s := h.Classes[0].Runner.DockerSummary(); s != "rootless" {
		t.Errorf("summary %q", s)
	}
}

func TestPrivilegedDockerOrAnotherImageIsHostAccess(t *testing.T) {
	for _, tc := range []struct {
		docker string
		access bool
	}{
		{`{"mode": "privileged"}`, true},
		{`{"image": "registry.example.org/mirror/docker:dind-rootless"}`, true},
		{`{"image": "docker:29-dind-rootless"}`, false},
		{`{"image": "docker.io/library/docker:dind-rootless@sha256:` + strings.Repeat("a", 64) + `"}`, false},
	} {
		raw, _ := dockerHost(tc.docker, "")
		h, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := h.Classes[0].HostAccess(); got != tc.access {
			t.Errorf("%s: host access %v", tc.docker, got)
		}
	}
}

func TestDockerSettingsAreChecked(t *testing.T) {
	for _, tc := range []struct{ docker, extra, want string }{
		{`{"mode": "root"}`, "", "rootless or privileged"},
		{`{"memoryMB": 4096}`, "", "daemon's share"},
		{`{"memoryMB": -1}`, "", "daemon's share"},
		{`{"image": "docker dind"}`, "", "is no image"},
		{`{"cpus": 2}`, "", "share of the class's CPU"},
	} {
		raw, _ := dockerHost(tc.docker, tc.extra)
		if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v", tc.docker, err)
		}
	}
	for _, runner := range []string{`"extraArgs": ["--network", "host"]`, `"extraArgs": ["--add-host=registry:10.0.0.5"]`, `"memory": "4g"`} {
		raw := []byte(`{"name": "build-1", "classes": [{"name": "img", "repo": "https://github.com/example-org/web",
		  "labels": ["img"], "weight": 2, "runner": {"image": "r", "command": ["/run.sh"], ` + runner + `, "docker": {}}}]}`)
		if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "runner.docker") {
			t.Errorf("%s with docker: err = %v", runner, err)
		}
	}
}

func TestACoordinatorCannotGiveANodeAPrivilegedDaemon(t *testing.T) {
	local := &Host{Name: "build-1", Report: &Report{URL: "https://overview.example/api/report"}, Central: &Central{}}
	doc := []byte(`{"classes": [
	  {"name": "img", "repo": "https://github.com/example-org/web", "labels": ["img"], "weight": 1, "runner": {"image": "i", "command": ["run"], "docker": {}}},
	  {"name": "kind", "repo": "https://github.com/example-org/web", "labels": ["kind"], "weight": 1, "runner": {"image": "i", "command": ["run"], "docker": {"mode": "privileged"}}}]}`)
	h, err := local.FromOverview(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	offered, skipped := h.Offer(capacity.Capacity{CPUs: 8, MemoryMB: 16384})
	if len(offered) != 1 || offered[0].Name != "img" || !strings.Contains(skipped["kind"], "hostAccess") {
		t.Fatalf("offered %v, skipped %v", offered, skipped)
	}
}
