package main

import (
	"log/slog"
	"os"
	"path/filepath"

	"github.com/coolcow/arsch/internal/jobstats"
)

// jobStatsFile keeps the node's finished jobs with what they used (package jobstats), beside
// its speed: at most jobstats.MaxRecords jobs of the last jobstats.MaxAge, below a megabyte.
var jobStatsFile = "/var/lib/arsch/jobs.jsonl"

// openJobStats opens the node's job statistics. Without its state directory the node keeps them
// in memory only, and loses them when it restarts.
func openJobStats(log *slog.Logger) *jobstats.Store {
	file := jobStatsFile
	if _, err := os.Stat(filepath.Dir(file)); err != nil {
		file = ""
	}
	s, err := jobstats.Open(file)
	if err != nil {
		log.Warn("job statistics not read; they start anew", "file", file, "error", err)
	}
	return s
}
