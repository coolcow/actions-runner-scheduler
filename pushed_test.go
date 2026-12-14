package main

import (
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/dispatch"
)

// A node reads what the coordinator says changed at once, and on its own only rarely while the
// coordinator tells it of changes; a coordinator that tells nothing keeps the minute.
func TestANodeReadsWhatTheCoordinatorSaysChanged(t *testing.T) {
	p := newPushed()
	cfg, ovr := "c1", "o1"
	p.knownConfig, p.knownOverrides = func() string { return cfg }, func() string { return ovr }
	every := p.every(time.Minute)
	if every() != time.Minute {
		t.Fatalf("before the first answer: %v", every())
	}
	p.heard(&dispatch.Versions{Config: "c1", Overrides: "o2"})
	if every() != safetyNet {
		t.Fatalf("while told of changes: %v", every())
	}
	select {
	case <-p.overrides:
	default:
		t.Fatal("changed overrides not read")
	}
	select {
	case <-p.config:
		t.Fatal("an unchanged configuration read")
	default:
	}
	// Versions the node does not know yet, or the coordinator does not keep, ask for nothing.
	cfg = ""
	p.heard(&dispatch.Versions{Config: "c9", Overrides: ""})
	if len(p.config) > 0 || len(p.overrides) > 0 {
		t.Fatal("read without a version to compare")
	}
	if v := p.known(); v != (dispatch.Versions{Overrides: "o1"}) {
		t.Fatalf("known: %+v", v)
	}
	// An older coordinator tells no versions: back to reading every minute.
	p.heard(nil)
	if every() != time.Minute {
		t.Fatalf("without versions: %v", every())
	}
}
