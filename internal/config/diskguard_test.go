package config

import (
	"strings"
	"testing"
)

func TestDiskGuardIsOnWithItsDefaults(t *testing.T) {
	h, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	g := h.Guard()
	if g == nil || g.MinFree != "10%" || g.TargetFree != "20%" || g.Path != "/var/lib/arsch" {
		t.Fatalf("guard %+v", g)
	}
	lo, hi := g.Thresholds()
	if lo.Of(200e9) != 20e9 || hi.Of(200e9) != 40e9 {
		t.Fatalf("thresholds %v %v", lo, hi)
	}
	off, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"diskGuard":{"off":true}`, 1)))
	if err != nil || off.Guard() != nil {
		t.Fatalf("off: %v %+v", err, off.Guard())
	}
}

func TestDiskGuardSettings(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`,
		`"reserveCpus":2,"diskGuard":{"minFree":"15GB","targetFree":"30 gb","path":"/data","keepImages":["ghcr.io/org/big"]}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := h.Guard().Thresholds()
	if lo.Of(1e12) != 15e9 || hi.Of(1e12) != 30e9 || lo.String() != "15GB" {
		t.Fatalf("thresholds %v %v", lo, hi)
	}
	for _, bad := range []string{
		`{"minFree":"ten"}`, `{"minFree":"-1GB"}`, `{"minFree":"100%"}`, `{"minFree":"20GB","targetFree":"10GB"}`,
		`{"minFree":"20%","targetFree":"10%"}`, `{"path":"relative"}`, `{"keepImages":["a b"]}`,
	} {
		if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"diskGuard":`+bad, 1))); err == nil || !strings.Contains(err.Error(), "diskGuard") {
			t.Errorf("%s: err = %v", bad, err)
		}
	}
}

func TestDiskGuardStaysWithTheNode(t *testing.T) {
	local, err := Parse([]byte(`{"name": "box", "report": {"url": "https://o.example/api/report"}, "central": {}, "diskGuard": {"minFree": "5GB"}}`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := local.FromOverview([]byte(centralDoc), []byte(sharedClasses))
	if err != nil {
		t.Fatal(err)
	}
	if g := c.Guard(); g.MinFree != "5GB" {
		t.Fatalf("guard %+v", g)
	}
	if _, err := local.FromOverview([]byte(strings.Replace(centralDoc, `"reserveCpus": 1`, `"reserveCpus": 1, "diskGuard": {"off": true}`, 1)), []byte(sharedClasses)); err == nil {
		t.Fatal("the overview switched the node's disk guard off")
	}
}
