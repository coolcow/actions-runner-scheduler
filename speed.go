package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/config"
)

// speedFile keeps the node's measured speed across restarts, beside the cached configuration.
var speedFile = filepath.Join(config.StateDir, "speed.json")

// speedWatch measures the node's speed of one core whenever it is quiet: no runner runs a job
// and the load is low (capacity.Quiet). It keeps the best value (capacity.Keep), so a busy
// moment does not make the node look slow, and the coordinator compares it between nodes.
type speedWatch struct {
	node interface {
		Busy() int
		SetSpeed(capacity.Speed)
	}
	file  string
	quiet func() bool
	bench func() float64
	now   func() time.Time
	log   *slog.Logger
	kept  capacity.Speed
}

// Every hour once measured; every five minutes until the node was quiet once.
const (
	speedEvery = time.Hour
	speedRetry = 5 * time.Minute
)

func newSpeedWatch(mgr interface {
	Busy() int
	SetSpeed(capacity.Speed)
}, root string, cpus int, log *slog.Logger) *speedWatch {
	return &speedWatch{node: mgr, file: speedFile, log: log, now: time.Now,
		quiet: func() bool { return capacity.Quiet(root, cpus) },
		bench: func() float64 { return capacity.Bench(3, time.Second) }}
}

// load takes the speed kept from an earlier run.
func (w *speedWatch) load() {
	if s := capacity.LoadSpeed(w.file); s.Score > 0 {
		w.kept = s
		w.node.SetSpeed(s)
	}
}

// measure measures once if the node is quiet, and says whether it did.
func (w *speedWatch) measure() bool {
	if w.node.Busy() > 0 || !w.quiet() {
		return false
	}
	score := w.bench()
	// Measuring takes a few seconds: a job that started meanwhile may have slowed it down.
	if score <= 0 || w.node.Busy() > 0 {
		return false
	}
	w.kept = capacity.Keep(w.kept, score, w.now())
	w.node.SetSpeed(w.kept)
	w.log.Info("speed measured", "mbPerSecond", round1(score), "kept", round1(w.kept.Score))
	if _, err := os.Stat(filepath.Dir(w.file)); err == nil {
		if err := capacity.SaveSpeed(w.file, w.kept); err != nil {
			w.log.Debug("speed not kept", "error", err)
		}
	}
	return true
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

func (w *speedWatch) run(ctx context.Context) {
	w.load()
	wait := 30 * time.Second // let the scheduler start its runners first
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		switch {
		case w.measure():
			wait = speedEvery
		case w.kept.Score > 0:
			wait = speedEvery
		default:
			wait = speedRetry
		}
	}
}
