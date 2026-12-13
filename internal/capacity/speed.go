package capacity

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Speed is the measured speed of one core of the node: how fast it compresses a fixed piece of
// text, in MB per second. The coordinator compares it between nodes, so a faster node gets a job
// first while it has room (docs/coordinator.md "Faster nodes first").
type Speed struct {
	Score      float64   `json:"score"`
	MeasuredAt time.Time `json:"measuredAt"`
}

// SpeedKeep is how long a measured speed stays the best one: a node keeps the best of its
// measurements, as a busy moment only makes one slower, but a newer one wins once it is older.
const SpeedKeep = 7 * 24 * time.Hour

// Keep is the speed to keep after a new measurement of score at now.
func Keep(old Speed, score float64, now time.Time) Speed {
	if score > old.Score || now.Sub(old.MeasuredAt) > SpeedKeep {
		return Speed{Score: score, MeasuredAt: now}
	}
	return old
}

// benchText is what Bench compresses: words from a fixed sequence, so every node does the same work.
var benchText = func() []byte {
	words := strings.Fields("the runner takes a job from the queue and starts a container with the class image " +
		"budget priority reservation aging node coordinator scale set label weight memory cpu exclusive " +
		"build test lint deploy release cache artifact checkout setup go node python docker compose")
	var b bytes.Buffer
	x := uint32(2463534242)
	for b.Len() < 1<<20 {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b.WriteString(words[x%uint32(len(words))])
		if x%11 == 0 {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
	}
	return b.Bytes()
}()

// Bench measures one core: it compresses benchText for about d per round, rounds times, and
// returns the best round in MB per second. It uses one goroutine and allocates little.
func Bench(rounds int, d time.Duration) float64 {
	w, _ := flate.NewWriter(io.Discard, flate.DefaultCompression)
	best := 0.0
	for range rounds {
		n, start := 0, time.Now()
		for time.Since(start) < d {
			w.Reset(io.Discard)
			_, _ = w.Write(benchText)
			_ = w.Close()
			n += len(benchText)
		}
		if mbs := float64(n) / 1e6 / time.Since(start).Seconds(); mbs > best {
			best = mbs
		}
	}
	return best
}

// LoadAverage is the load of the last minute, -1 when unknown.
func LoadAverage(root string) float64 {
	raw, err := os.ReadFile(filepath.Join(root, "proc/loadavg"))
	if err != nil {
		return -1
	}
	f := strings.Fields(string(raw))
	if len(f) == 0 {
		return -1
	}
	l, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return -1
	}
	return l
}

// Quiet reports whether the node is quiet enough to measure its speed: a known load below a
// quarter of its cores.
func Quiet(root string, cpus int) bool {
	l := LoadAverage(root)
	return l >= 0 && l < max(0.5, float64(cpus)/4)
}

// cpuModel reads the CPU's name and its highest clock in MHz, for information only: a virtual
// machine often shows a generic model, and the clock says little across generations.
func cpuModel(root string) (string, int) {
	model := ""
	mhz := 0.0
	if f, err := os.Open(filepath.Join(root, "proc/cpuinfo")); err == nil {
		s := bufio.NewScanner(f)
		for s.Scan() {
			k, v, ok := strings.Cut(s.Text(), ":")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case model == "" && (k == "model name" || k == "Model" || k == "cpu model"):
				model = v
			case mhz == 0 && k == "cpu MHz":
				mhz, _ = strconv.ParseFloat(v, 64)
			}
		}
		f.Close()
	}
	if raw, err := os.ReadFile(filepath.Join(root, "sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq")); err == nil {
		if khz, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && khz > 0 {
			mhz = float64(khz) / 1000
		}
	}
	return strings.Join(strings.Fields(model), " "), int(mhz + 0.5)
}

// LoadSpeed reads a kept speed; zero when there is none.
func LoadSpeed(path string) Speed {
	var s Speed
	raw, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	if s.Score < 0 {
		s = Speed{}
	}
	return s
}

// SaveSpeed keeps a speed for the next start.
func SaveSpeed(path string, s Speed) error {
	raw, _ := json.Marshal(s)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
