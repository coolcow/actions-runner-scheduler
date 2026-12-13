package config

import (
	"github.com/coolcow/actions-runner-scheduler/internal/capacity"
	"slices"
	"strings"
	"testing"
)

const centralDoc = `{"reserveCpus": 1, "classes": [
  {"name": "web", "repo": "https://github.com/example-org/web", "labels": ["x"], "weight": 1, "runner": {"image": "i", "command": ["run"]}},
  {"name": "dind", "repo": "https://github.com/example-org/web", "labels": ["y"], "weight": 1, "runner": {"image": "i", "command": ["run"], "volumes": ["/var/run/docker.sock:/var/run/docker.sock"]}}
], "catalog": {"classes": ["shared"]}}`

const sharedClasses = `{"classes": [
  {"name": "shared", "repo": "https://github.com/example-org/api", "labels": ["z"], "weight": 2, "runner": {"image": "i", "command": ["run"]}},
  {"name": "other", "repo": "https://github.com/example-org/api", "labels": ["o"], "weight": 2, "runner": {"image": "i", "command": ["run"]}}
]}`

func TestAMachineTakesItsConfigurationFromTheOverview(t *testing.T) {
	local, err := Parse([]byte(`{"name": "box", "statusAddr": "127.0.0.1:8095", "report": {"url": "https://o.example/api/report"}, "central": {}}`))
	if err != nil {
		t.Fatalf("a central host.json needs no classes: %v", err)
	}
	if local.Central.CacheFile == "" || local.Central.IntervalSeconds != 60 {
		t.Errorf("defaults: %+v", local.Central)
	}
	h, err := local.FromOverview([]byte(centralDoc), []byte(sharedClasses))
	if err != nil {
		t.Fatal(err)
	}
	if h.Name != "box" || h.StatusAddr != "127.0.0.1:8095" || h.ReserveCPUs != 1 || h.Catalog != nil {
		t.Errorf("merged: %+v", h)
	}
	var names []string
	for _, c := range h.Classes {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"web", "dind", "shared"}) {
		t.Errorf("classes %v", names)
	}
	// A class that reaches into the machine needs the machine's own consent.
	offered, skipped := h.Offer(capacity.Capacity{CPUs: 8, MemoryMB: 16384})
	if len(offered) != 2 || !strings.Contains(skipped["dind"], "hostAccess") {
		t.Errorf("offered %d, skipped %v", len(offered), skipped)
	}
	local.Central.HostAccess = true
	h, _ = local.FromOverview([]byte(centralDoc), []byte(sharedClasses))
	if offered, _ := h.Offer(capacity.Capacity{CPUs: 8, MemoryMB: 16384}); len(offered) != 3 {
		t.Errorf("with hostAccess: %d offered", len(offered))
	}

	for doc, want := range map[string]string{
		`{"name": "evil", "classes": []}`:             "belong(s) to the machine",
		`{"githubApp": {"viaOverview": true}}`:        "belong(s) to the machine",
		`{"classes": []}`:                             "no classes",
		`{"catalog": {"classes": ["missing"]}}`:       "missing",
		`{"classes": [{"name": "Bad", "repo": "x"}]}`: "classes[0]",
	} {
		if _, err := local.FromOverview([]byte(doc), []byte(sharedClasses)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", doc, err, want)
		}
	}
	if _, err := Parse([]byte(`{"name": "box", "central": {}}`)); err == nil || !strings.Contains(err.Error(), "central needs report") {
		t.Errorf("central without report: %v", err)
	}
}

func TestLocalKeysStayOnTheMachine(t *testing.T) {
	doc, err := WithoutLocalKeys([]byte(`{"name": "box", "report": {"url": "u"}, "central": {}, "statusAddr": ":1", "tokenEnv": "T", "githubApp": {}, "reserveCpus": 2}`))
	if err != nil || strings.TrimSpace(string(doc)) != "{\n  \"reserveCpus\": 2\n}" {
		t.Fatalf("%s, %v", doc, err)
	}
	if keys := OverviewKeys([]byte(`{"name": "box", "classes": [], "reserveCpus": 1}`)); !slices.Equal(keys, []string{"classes", "reserveCpus"}) {
		t.Errorf("overview keys %v", keys)
	}
	if err := CheckSharedClasses([]byte(sharedClasses)); err != nil {
		t.Error(err)
	}
	if err := CheckSharedClasses([]byte(`{"classes": [{"name": "a"}]}`)); err == nil {
		t.Error("invalid shared class accepted")
	}
}
