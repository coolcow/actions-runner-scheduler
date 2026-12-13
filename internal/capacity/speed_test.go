package capacity

import (
	"path/filepath"
	"testing"
	"time"
)

func TestKeepTheBestUntilItIsOld(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	s := Keep(Speed{}, 50, t0)
	if s.Score != 50 {
		t.Fatalf("first: %+v", s)
	}
	if s = Keep(s, 40, t0.Add(time.Hour)); s.Score != 50 || !s.MeasuredAt.Equal(t0) {
		t.Fatalf("a slower measurement replaced the best: %+v", s)
	}
	if s = Keep(s, 60, t0.Add(2*time.Hour)); s.Score != 60 {
		t.Fatalf("a faster one did not: %+v", s)
	}
	if s = Keep(s, 30, t0.Add(2*time.Hour+SpeedKeep+time.Minute)); s.Score != 30 {
		t.Fatalf("an old best stayed: %+v", s)
	}
}

func TestBenchMeasuresSomething(t *testing.T) {
	if mbs := Bench(2, 20*time.Millisecond); mbs <= 0 {
		t.Fatalf("got %v", mbs)
	}
}

func TestQuietFollowsTheLoad(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "proc/loadavg"), "0.40 0.30 0.20 1/100 1234\n")
	if !Quiet(root, 4) {
		t.Error("load 0.4 on 4 cores is quiet")
	}
	write(t, filepath.Join(root, "proc/loadavg"), "3.10 2.00 1.00 1/100 1234\n")
	if Quiet(root, 4) {
		t.Error("load 3.1 on 4 cores is not quiet")
	}
	if Quiet(t.TempDir(), 4) {
		t.Error("an unknown load is not quiet")
	}
}

func TestCPUModelAndClock(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "proc/cpuinfo"), "processor\t: 0\nmodel name\t: Example  CPU 9000 @ 3.00GHz\ncpu MHz\t\t: 1200.000\n")
	if m, mhz := cpuModel(root); m != "Example CPU 9000 @ 3.00GHz" || mhz != 1200 {
		t.Fatalf("got %q %d", m, mhz)
	}
	write(t, filepath.Join(root, "sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq"), "4500000\n")
	if _, mhz := cpuModel(root); mhz != 4500 {
		t.Fatalf("max clock: got %d", mhz)
	}
}

func TestSpeedSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "speed.json")
	if s := LoadSpeed(path); s.Score != 0 {
		t.Fatalf("nothing kept yet: %+v", s)
	}
	want := Speed{Score: 42.5, MeasuredAt: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)}
	if err := SaveSpeed(path, want); err != nil {
		t.Fatal(err)
	}
	if got := LoadSpeed(path); got != want {
		t.Fatalf("got %+v", got)
	}
}
