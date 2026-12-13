package main

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/capacity"
)

type fakeNode struct {
	busy  int
	speed *capacity.Speed
}

func (f *fakeNode) Busy() int                 { return f.busy }
func (f *fakeNode) SetSpeed(s capacity.Speed) { f.speed = &s }

func TestSpeedIsMeasuredOnlyWhenQuiet(t *testing.T) {
	node := &fakeNode{}
	quiet, runs := false, 0
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	w := &speedWatch{node: node, file: filepath.Join(t.TempDir(), "speed.json"), log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		now: func() time.Time { return now }, quiet: func() bool { return quiet },
		bench: func() float64 { runs++; return 100 }}
	if w.measure() || runs != 0 {
		t.Fatal("measured under load")
	}
	quiet, node.busy = true, 1
	if w.measure() || runs != 0 {
		t.Fatal("measured while a runner has a job")
	}
	node.busy = 0
	if !w.measure() || node.speed == nil || node.speed.Score != 100 {
		t.Fatalf("not measured when quiet: %+v", node.speed)
	}

	// A new start reads the kept value before it can measure again.
	again := &fakeNode{}
	w2 := &speedWatch{node: again, file: w.file}
	w2.load()
	if again.speed == nil || again.speed.Score != 100 {
		t.Fatalf("kept speed not loaded: %+v", again.speed)
	}
}
