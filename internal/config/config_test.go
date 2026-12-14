package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/capacity"
)

const valid = `{"name":"main","reserveCpus":2,"reserveMemoryMB":4096,"classes":[
 {"name":"check","repo":"https://github.com/o/r","labels":["check"],"weight":1,"priority":6,
  "runner":{"image":"i","command":["/actions-runner/run.sh"]}}]}`

func TestValidConfigGetsDefaults(t *testing.T) {
	h, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if h.RunnerGroup != "default" || h.TokenEnv != "GITHUB_RUNNER_ACCESS_TOKEN" {
		t.Fatalf("defaults: %+v", h)
	}
	if got := h.ScaleSetName(h.Classes[0]); got != "check-main" {
		t.Fatalf("scale set name %q", got)
	}
}

func TestInvalidConfigsNameTheProblem(t *testing.T) {
	cases := map[string]string{
		`"reserveCpus":2`:                      `"reserveCpus":-1`,
		`"weight":1`:                           `"weight":0`,
		`"labels":["check"]`:                   `"labels":[]`,
		`https://github.com/o/r`:               `http://github.com/o`,
		`"name":"check"`:                       `"name":"Check!"`,
		`"command":["/actions-runner/run.sh"]`: `"command":[]`,
		`"priority":6`:                         `"priority":6,"unknown":1`,
		`"weight":1,`:                          `"weight":1,"warm":-1,`,
		`"weight":1,"priority"`:                `"weight":1,"warm":21,"priority"`,
	}
	for from, to := range cases {
		if _, err := Parse([]byte(strings.Replace(valid, from, to, 1))); err == nil {
			t.Errorf("%s accepted", to)
		}
	}
}

func TestOfferFollowsTheMeasuredHost(t *testing.T) {
	h, err := Parse([]byte(`{"name":"x","reserveCpus":2,"reserveMemoryMB":4096,"classes":[
 {"name":"gpu-e2e","repo":"https://github.com/o/r","labels":["gpu"],"weight":2,"requires":["gpu"],"runner":{"image":"i","command":["/r"]}},
 {"name":"e2e","repo":"https://github.com/o/r","labels":["e2e"],"weight":4,"runner":{"image":"i","command":["/r"]}},
 {"name":"big","repo":"https://github.com/o/r","labels":["big"],"weight":1,"memoryMB":16000,"runner":{"image":"i","command":["/r"]}},
 {"name":"check","repo":"https://github.com/o/r","labels":["c"],"weight":1,"runner":{"image":"i","command":["/r"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	laptop := capacity.Capacity{CPUs: 4, MemoryMB: 16000}
	if b := h.Budget(laptop); b.CPU != 2 || b.MemoryMB != 11904 {
		t.Fatalf("budget %+v", b)
	}
	offered, skipped := h.Offer(laptop)
	if len(offered) != 1 || offered[0].Name != "check" || len(skipped) != 3 {
		t.Fatalf("offered %v skipped %v", offered, skipped)
	}
	offered, _ = h.Offer(capacity.Capacity{CPUs: 8, MemoryMB: 32000, GPUs: []string{"amd"}})
	if len(offered) != 4 {
		t.Fatalf("offered %v", offered)
	}
}

func TestExampleConfigsAreValid(t *testing.T) {
	files, _ := filepath.Glob("../../examples/*host*.json")
	if len(files) < 3 {
		t.Fatalf("examples: %v", files)
	}
	for _, f := range files {
		if _, err := Load(f); err != nil {
			t.Error(f, err)
		}
	}
}

func TestHostChoosesWhatItOffers(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`,
		`"reserveCpus":2,"offerCpus":4,"offerMemoryMB":8192,"lifetime":"temporary","report":{"url":"https://overview.example/api/report"}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if h.Lifetime != LifetimeTemporary || h.Report.TokenEnv != "RUNNER_SCHEDULER_REPORT_TOKEN" || h.Report.IntervalSeconds != 10 {
		t.Fatalf("defaults: %+v %+v", h, h.Report)
	}
	if b := h.Budget(capacity.Capacity{CPUs: 16, MemoryMB: 32000}); b.CPU != 4 || b.MemoryMB != 8192 {
		t.Fatalf("offer cap ignored: %+v", b)
	}
	if b := h.Budget(capacity.Capacity{CPUs: 4, MemoryMB: 8000}); b.CPU != 2 || b.MemoryMB != 3904 {
		t.Fatalf("offer above what is free: %+v", b)
	}
	if p, _ := Parse([]byte(valid)); p.Lifetime != LifetimePermanent || p.Report != nil {
		t.Fatalf("default lifetime %q", p.Lifetime)
	}
	for _, bad := range []string{`"lifetime":"sometimes"`, `"offerCpus":-1`, `"report":{"url":"ftp://x"}`,
		`"externalLoad":{"ignore":["["]}`, `"externalLoad":{"windowMinutes":-1}`} {
		if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,`+bad, 1))); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestUpdateGetsDefaultsAndNeedsAReport(t *testing.T) {
	withReport := strings.Replace(valid, `"name":"main",`, `"name":"main","report":{"url":"https://overview.example/api/report"},`, 1)
	h, err := Parse([]byte(strings.Replace(withReport, `"name":"main",`, `"name":"main","update":{"auto":true},`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	u := h.Update
	if !u.Auto || u.Repo != "coolcow/arsch" || u.TokenEnv != "GITHUB_RUNNER_ACCESS_TOKEN" ||
		u.Image != "ghcr.io/coolcow/arsch" || u.RegistryTokenEnv != "RUNNER_SCHEDULER_REGISTRY_TOKEN" {
		t.Fatalf("defaults: %+v", u)
	}
	for _, bad := range []string{
		strings.Replace(valid, `"name":"main",`, `"name":"main","update":{},`, 1),
		strings.Replace(withReport, `"name":"main",`, `"name":"main","update":{"image":"ghcr.io/o/s:v1"},`, 1),
		strings.Replace(withReport, `"name":"main",`, `"name":"main","update":{"repo":"nope"},`, 1),
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	if _, err := Parse([]byte(strings.Replace(withReport, `"name":"main",`, `"name":"main","update":{"image":"registry.local:5000/team/scheduler"},`, 1))); err != nil {
		t.Errorf("registry with port: %v", err)
	}
}

func TestPreferencePerNodeAndClass(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"preference":{"factor":0.5,"classes":{"e2e":2}}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if f := h.PreferenceOf("check"); f == nil || *f != 0.5 {
		t.Errorf("check: got %v, want the node's 0.5", f)
	}
	if f := h.PreferenceOf("e2e"); f == nil || *f != 2 {
		t.Errorf("e2e: got %v, want the class's 2", f)
	}
	plain, _ := Parse([]byte(valid))
	if f := plain.PreferenceOf("check"); f != nil {
		t.Errorf("without preference: got %v, want nil (the default 1)", *f)
	}
	for _, bad := range []string{`{"factor":-1}`, `{"classes":{"e2e":-0.5}}`, `{"factor":1000}`} {
		if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"preference":`+bad, 1))); err == nil {
			t.Errorf("preference %s accepted", bad)
		}
	}
}

func TestWarmRunnersReachThePlanner(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"weight":1,`, `"weight":1,"warm":2,`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Classes[0].PlanClass().Warm; got != 2 {
		t.Fatalf("warm %d", got)
	}
}
