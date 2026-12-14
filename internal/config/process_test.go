package config

import (
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/capacity"
)

const processClasses = `{"name":"win-1","classes":[
 {"name":"win-e2e","repo":"https://github.com/o/r","labels":["self-hosted","windows"],"weight":2,"memoryMB":4096,
  "runner":{"kind":"process","version":"2.330.0","env":{"FOO":"bar"}}},
 {"name":"linux","repo":"https://github.com/o/r","labels":["linux"],"weight":1,"runner":{"image":"i","command":["/r"]}}]}`

func TestProcessClassNeedsNoImage(t *testing.T) {
	h, err := Parse([]byte(processClasses))
	if err != nil {
		t.Fatal(err)
	}
	r := h.Classes[0].Runner
	if !r.IsProcess() || r.RunnerVersion() != "2.330.0" || h.Classes[1].Runner.IsProcess() {
		t.Fatalf("runner %+v", r)
	}
	if !h.Classes[0].HostAccess() {
		t.Fatal("a process class runs on the machine itself: host access")
	}
	if (Runner{Kind: KindProcess}).RunnerVersion() != "latest" {
		t.Fatal("default version")
	}
}

func TestProcessClassRefusesWhatOnlyContainersHave(t *testing.T) {
	cases := map[string]string{
		"public repository": `"runner":{"kind":"process"},"allowPublicRepository":true`,
		"image":             `"runner":{"kind":"process","image":"i"}`,
		"volumes":           `"runner":{"kind":"process","volumes":["/a:/b"]}`,
		"extraArgs":         `"runner":{"kind":"process","extraArgs":["--privileged"]}`,
		"version":           `"runner":{"kind":"process","version":"main"}`,
		"actions cache":     `"runner":{"kind":"process"},"actionsCache":true`,
		"unknown kind":      `"runner":{"kind":"vm"}`,
		"version of image":  `"runner":{"image":"i","command":["/r"],"version":"2.330.0"}`,
	}
	for name, runner := range cases {
		doc := `{"name":"win-1","classes":[{"name":"c","repo":"https://github.com/o/r","labels":["l"],"weight":1,` + runner + `}]}`
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestEachNodeOffersTheKindsItCanStart(t *testing.T) {
	h, err := Parse([]byte(processClasses))
	if err != nil {
		t.Fatal(err)
	}
	c := capacity.Capacity{CPUs: 8, MemoryMB: 16000}
	offered, skipped := h.Offer(c)
	if len(offered) != 1 || offered[0].Name != "linux" || !strings.Contains(skipped["win-e2e"], "Windows nodes only") {
		t.Fatalf("linux node: offered %v skipped %v", offered, skipped)
	}
	c.GOOS = "windows"
	offered, skipped = h.Offer(c)
	if len(offered) != 1 || offered[0].Name != "win-e2e" || !strings.Contains(skipped["linux"], "no containers") {
		t.Fatalf("windows node: offered %v skipped %v", offered, skipped)
	}
}

func TestProcessClassFromTheOverviewNeedsTheNodesConsent(t *testing.T) {
	local, err := Parse([]byte(`{"name":"win-1","report":{"url":"https://c.example/api/report"},"coordinator":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	doc := []byte(`{"classes":[{"name":"win-e2e","repo":"https://github.com/o/r","labels":["windows"],"weight":1,"runner":{"kind":"process"}}]}`)
	h, err := local.FromOverview(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, skipped := h.Offer(capacity.Capacity{CPUs: 4, MemoryMB: 8000, GOOS: "windows"})
	if !strings.Contains(skipped["win-e2e"], "hostAccess") {
		t.Fatalf("skipped %v", skipped)
	}
}
