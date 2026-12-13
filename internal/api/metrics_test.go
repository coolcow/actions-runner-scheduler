package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The metrics of the fixture hosts are the ones in testdata/metrics.txt (go test -update rewrites
// it), and they are valid Prometheus text: every family has one HELP and one TYPE before its
// samples, and no series appears twice.
func TestMetrics(t *testing.T) {
	e := setup(t, `{}`)
	e.now = clock.Add(30 * time.Second)
	a := e.get("/api/v1/metrics", readToken)
	if a.code != 200 {
		t.Fatalf("%d %s", a.code, a.body)
	}

	path := filepath.Join("testdata", "metrics.txt")
	if *rewrite {
		if err := os.WriteFile(path, []byte(a.body), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if want, err := os.ReadFile(path); err != nil {
		t.Errorf("%v (go test ./internal/api -update writes it)", err)
	} else if string(want) != a.body {
		t.Errorf("the metrics changed. If that is meant: go test ./internal/api -update\n got:\n%s\nwant:\n%s", a.body, want)
	}

	line := regexp.MustCompile(`^([a-z_]+)(\{[a-z_]+="(?:[^"\\]|\\.)*"(?:,[a-z_]+="(?:[^"\\]|\\.)*")*\})? (-?[0-9.e+]+)$`)
	help, typ, series := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(strings.TrimSuffix(a.body, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "# HELP "):
			name := strings.Fields(l)[2]
			if help[name] {
				t.Errorf("HELP of %s twice", name)
			}
			help[name] = true
		case strings.HasPrefix(l, "# TYPE "):
			f := strings.Fields(l)
			if typ[f[2]] || !help[f[2]] || f[3] != "gauge" {
				t.Errorf("bad TYPE line %q", l)
			}
			typ[f[2]] = true
		default:
			m := line.FindStringSubmatch(l)
			if m == nil {
				t.Errorf("not a sample: %q", l)
				continue
			}
			if !typ[m[1]] {
				t.Errorf("sample before the TYPE of its family: %q", l)
			}
			if series[m[1]+m[2]] {
				t.Errorf("series twice: %q", l)
			}
			series[m[1]+m[2]] = true
		}
	}

	for _, want := range []string{
		`runner_scheduler_host_up{host="build-1"} 1`,
		`runner_scheduler_host_up{host="gpu-1"} 0`,
		`runner_scheduler_host_status{host="laptop-1",status="left"} 1`,
		`runner_scheduler_class_waiting_jobs{host="build-1",class="app-check",repo="example-org/app"} 2`,
		// Waiting since four minutes before the clock, asked thirty seconds after it.
		`runner_scheduler_class_oldest_wait_seconds{host="build-1",class="app-check",repo="example-org/app"} 270`,
		`runner_scheduler_class_held{host="build-1",class="app-check",repo="example-org/app",reason="exclusive"} 1`,
		`runner_scheduler_class_cpu_used_cores{host="build-1",class="release-build",repo="example-org/app"} 3.1`,
		`runner_scheduler_class_memory_throttled_runners{host="build-1",class="release-build",repo="example-org/app"} 1`,
		`runner_scheduler_host_budget_memory_bytes{host="build-1"} 10276044800`,
	} {
		if !strings.Contains(a.body, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	// A host that fell silent shows no runners it may no longer have.
	if strings.Contains(a.body, `class_runners{host="gpu-1"`) {
		t.Error("the lost host still reports its runners")
	}
}

func TestMetricsLabelsAreEscaped(t *testing.T) {
	if got := labelText([]string{"repo", "a\"b\\c\nd"}); got != `{repo="a\"b\\c\nd"}` {
		t.Fatalf("%s", got)
	}
}
