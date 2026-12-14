package jobstats

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)

func job(class string, i int, cpu float64, memMB int) Record {
	start := t0.Add(time.Duration(i) * time.Minute)
	return Record{Class: class, Queued: start.Add(-time.Duration(i%5) * time.Second), Started: start, Ended: start.Add(time.Duration(60+i) * time.Second),
		Result: "Succeeded", Samples: 4, CPUMean: cpu, CPUMax: cpu * 1.5, MemoryMaxMB: memMB, MemoryLimitMB: 3072}
}

func TestMeterFill(t *testing.T) {
	var m Meter
	r := Record{}
	m.Fill(&r)
	if r.Samples != 0 {
		t.Fatalf("an empty meter fills nothing: %+v", r)
	}
	m.Add(0.5, 300, 1024, -1)
	m.Add(1.5, 900, 1024, 0)
	m.Add(1.0, 600, 1024, 2)
	m.Fill(&r)
	if r.Samples != 3 || r.CPUMean != 1 || r.CPUMax != 1.5 || r.MemoryMaxMB != 900 || r.MemoryLimitMB != 1024 || r.OOMKills != 2 {
		t.Fatalf("got %+v", r)
	}
}

func TestSummarize(t *testing.T) {
	var rs []Record
	for i := range 20 {
		rs = append(rs, job("build", i, float64(i%4)*0.5, 500+i*10))
	}
	rs[3].Result = "Failed"
	rs[4].Samples = 0
	rs[5].OOMKills = 1
	rs = append(rs, job("lint", 0, 1, 100))
	s := Summarize(rs)
	b := s["build"]
	if b.Jobs != 20 || b.Failed != 1 || b.Measured != 19 || b.OOMJobs != 1 || !b.Since.Equal(t0) {
		t.Fatalf("build: %+v", b)
	}
	if b.DurationSeconds.P50 != 69 || b.DurationSeconds.Max != 79 {
		t.Fatalf("duration %+v", b.DurationSeconds)
	}
	if b.MemoryMB.Max != 690 || b.WaitSeconds.Max != 4 {
		t.Fatalf("memory %+v wait %+v", b.MemoryMB, b.WaitSeconds)
	}
	if s["lint"].Jobs != 1 {
		t.Fatalf("lint: %+v", s["lint"])
	}
}

func summary(n int, cpuMean, cpuMax, mem float64, oom int) Summary {
	return Summary{Jobs: n, Measured: n, OOMJobs: oom,
		CPUMean:  &Spread{P50: cpuMean, P90: cpuMean, P95: cpuMean, Max: cpuMean},
		CPUMax:   &Spread{P50: cpuMax, P90: cpuMax, P95: cpuMax, Max: cpuMax},
		MemoryMB: &Spread{P50: mem, P90: mem, P95: mem, Max: mem}}
}

func TestSuggest(t *testing.T) {
	cases := []struct {
		name       string
		s          Summary
		c          Configured
		weight, mb int
		why        string
	}{
		{"too few jobs", summary(MinJobs-1, 1, 1, 100, 0), Configured{Weight: 2, MemoryMB: 2048}, -1, -1, ""},
		{"memory far too high", summary(40, 0.8, 1.6, 700, 0), Configured{Weight: 2, MemoryMB: 3072, Burst: true}, 1, 1024, "below 700 MB"},
		{"memory fits", summary(40, 0.8, 1.6, 1600, 0), Configured{Weight: 2, MemoryMB: 2048, Burst: true}, 1, 2048, "fits"},
		{"memory tight", summary(40, 0.8, 1.6, 1900, 0), Configured{Weight: 2, MemoryMB: 2048, Burst: true}, 1, 2560, "tight"},
		{"out of memory", summary(40, 0.8, 1.6, 1000, 2), Configured{Weight: 2, MemoryMB: 2048, Burst: true}, 1, 2560, "ran out of memory"},
		{"burst: mean decides", summary(40, 1.6, 3.9, 1000, 0), Configured{Weight: 4, MemoryMB: 1024, Burst: true}, 2, 1280, "idle cores"},
		{"no burst: peaks decide", summary(40, 0.6, 1.4, 1000, 0), Configured{Weight: 4, MemoryMB: 1024}, 2, 1280, "up to 1.4 cores"},
		{"no burst at the limit keeps it", summary(40, 1.9, 2, 1000, 0), Configured{Weight: 2, MemoryMB: 1024}, 2, 1280, "whole limit"},
		{"weight fits", summary(40, 1.6, 2.5, 1000, 0), Configured{Weight: 2, MemoryMB: 1024, Burst: true}, 2, 1280, "fits: jobs use 1.6"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := Suggest(c.s, c.c)
			if c.weight < 0 {
				if g != nil {
					t.Fatalf("want none, got %+v", g)
				}
				return
			}
			if g == nil {
				t.Fatal("no suggestion")
			}
			if g.Weight != c.weight || g.MemoryMB != c.mb {
				t.Fatalf("got weight %d memory %d (%s / %s), want %d / %d", g.Weight, g.MemoryMB, g.WeightWhy, g.MemoryWhy, c.weight, c.mb)
			}
			if !strings.Contains(g.WeightWhy+" "+g.MemoryWhy, c.why) {
				t.Fatalf("reasons %q / %q lack %q", g.WeightWhy, g.MemoryWhy, c.why)
			}
		})
	}
}

func TestStoreKeepsAndTrims(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.jsonl")
	s, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	now := t0
	s.Now = func() time.Time { return now }
	old := job("build", 0, 1, 100)
	old.Started, old.Ended = t0.Add(-MaxAge-time.Hour), t0.Add(-MaxAge-time.Minute)
	if err := s.Add(old); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := s.Add(job("build", i, 1, 100)); err != nil {
			t.Fatal(err)
		}
	}
	if sum, ok := s.Summary("build"); !ok || sum.Jobs != 3 {
		t.Fatalf("the old job counts: %+v", sum)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
	// Reopened, the node has its jobs again, without the old one, and garbage is skipped.
	f, _ := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("not json\n")
	_ = f.Close()
	s2, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s2.Records()); n != 3 {
		t.Fatalf("reopened with %d records", n)
	}
}

func TestStoreBoundsTheFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.jsonl")
	s, _ := Open(file)
	s.Now = func() time.Time { return t0.Add(48 * time.Hour) }
	for i := range MaxRecords*5/4 + 1 {
		r := job("build", 0, 1, 100)
		r.RunID = int64(i)
		if err := s.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	rs := s.Records()
	if len(rs) != MaxRecords || rs[len(rs)-1].RunID != MaxRecords*5/4 {
		t.Fatalf("kept %d, newest %d", len(rs), rs[len(rs)-1].RunID)
	}
	b, _ := os.ReadFile(file)
	if lines := strings.Count(string(b), "\n"); lines != MaxRecords {
		t.Fatalf("file has %d lines", lines)
	}
	if len(b) > 1<<20 {
		t.Fatalf("file is %d bytes", len(b))
	}
}

func TestMemoryOnly(t *testing.T) {
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(job("build", 0, 1, 100)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Summary("build"); !ok {
		t.Fatal("no summary")
	}
}
