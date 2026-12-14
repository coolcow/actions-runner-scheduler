package jobstats

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Summary sums up the kept jobs of one class on a node.
type Summary struct {
	// Jobs is how many jobs the node kept, Since when the oldest of them started; Failed is how
	// many did not succeed.
	Jobs   int       `json:"jobs"`
	Since  time.Time `json:"since"`
	Failed int       `json:"failed,omitempty"`
	// WaitSeconds is from GitHub's queue to the runner, over the jobs whose queue time is known;
	// DurationSeconds is from the runner taking the job to its end.
	WaitSeconds     *Spread `json:"waitSeconds,omitempty"`
	DurationSeconds Spread  `json:"durationSeconds"`
	// Measured is how many jobs ran long enough to be measured; the spreads below cover them.
	Measured int `json:"measured"`
	// CPUMean is each job's mean CPU in cores, CPUMax its highest measurement; MemoryMB is each
	// job's highest memory without the page cache.
	CPUMean  *Spread `json:"cpuMean,omitempty"`
	CPUMax   *Spread `json:"cpuMax,omitempty"`
	MemoryMB *Spread `json:"memoryMB,omitempty"`
	// OOMJobs is how many jobs lost a process to the kernel for lack of memory.
	OOMJobs int `json:"oomJobs,omitempty"`
	// Suggestion is what to reserve per runner, from the jobs measured here; nil until MinJobs
	// were measured. The node sets it, as it knows the class's configuration.
	Suggestion *Suggestion `json:"suggestion,omitempty"`
}

// Spread is how a value spread over the jobs: the median, the 90th and 95th percentile and
// the highest.
type Spread struct {
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	P95 float64 `json:"p95"`
	Max float64 `json:"max"`
}

// Summarize sums up the records per class.
func Summarize(records []Record) map[string]Summary {
	by := map[string][]Record{}
	for _, r := range records {
		by[r.Class] = append(by[r.Class], r)
	}
	out := make(map[string]Summary, len(by))
	for class, rs := range by {
		s := Summary{Jobs: len(rs), Since: rs[0].Started}
		var wait, dur, cpu, cpuMax, mem []float64
		for _, r := range rs {
			if r.Started.Before(s.Since) {
				s.Since = r.Started
			}
			if failed(r.Result) {
				s.Failed++
			}
			if !r.Queued.IsZero() && !r.Started.Before(r.Queued) {
				wait = append(wait, r.Started.Sub(r.Queued).Seconds())
			}
			dur = append(dur, max(0, r.Ended.Sub(r.Started).Seconds()))
			if r.Samples > 0 {
				s.Measured++
				cpu, cpuMax, mem = append(cpu, r.CPUMean), append(cpuMax, r.CPUMax), append(mem, float64(r.MemoryMaxMB))
			}
			if r.OOMKills > 0 {
				s.OOMJobs++
			}
		}
		s.WaitSeconds = spreadOf(wait)
		s.DurationSeconds = *spreadOf(dur)
		s.CPUMean, s.CPUMax, s.MemoryMB = spreadOf(cpu), spreadOf(cpuMax), spreadOf(mem)
		out[class] = s
	}
	return out
}

func failed(result string) bool {
	r := strings.ToLower(result)
	return r != "" && r != "succeeded" && r != "success" && r != "skipped"
}

// spreadOf returns nil for no values; percentiles by nearest rank.
func spreadOf(v []float64) *Spread {
	if len(v) == 0 {
		return nil
	}
	s := slices.Clone(v)
	slices.Sort(s)
	rank := func(p float64) float64 { return s[max(0, int(math.Ceil(p*float64(len(s))))-1)] }
	return &Spread{P50: rank(0.5), P90: rank(0.9), P95: rank(0.95), Max: s[len(s)-1]}
}

// Suggestion is a weight and memory to reserve per runner of a class, each with why. Where the
// measured jobs give no reason to change, it repeats the configured value.
type Suggestion struct {
	Weight    int    `json:"weight"`
	WeightWhy string `json:"weightWhy"`
	MemoryMB  int    `json:"memoryMB"`
	MemoryWhy string `json:"memoryWhy"`
}

// Configured is what a class reserves now: its weight, its memory and the CPU quota of its
// runners (the weight unless set), and whether they may burst beyond it.
type Configured struct {
	Weight   int
	MemoryMB int
	CPUs     float64
	Burst    bool
}

// memoryStep rounds memory suggestions up to a multiple of it.
const memoryStep = 256

// Suggest says what to reserve per runner from the measured jobs; nil before MinJobs were
// measured.
//
// Memory: the 95th percentile with a quarter on top, and at least the highest job seen, rounded
// up to 256 MB; after a job ran out of memory, at least a quarter more than now. A change
// smaller than 256 MB or a tenth is not worth it, so the configured value stays.
//
// Weight: what the jobs use on the mean (the 90th percentile of their means), as the weight
// only decides how many runners share the node. Runners without burst also need their peaks,
// as their weight is their CPU limit, and a class whose runners already run at that limit
// keeps it.
func Suggest(s Summary, c Configured) *Suggestion {
	if s.Measured < MinJobs || s.CPUMean == nil || s.MemoryMB == nil {
		return nil
	}
	g := &Suggestion{Weight: c.Weight, MemoryMB: c.MemoryMB}

	m := s.MemoryMB
	want := roundUp(max(m.P95*1.25, m.Max), memoryStep)
	switch {
	case s.OOMJobs > 0:
		g.MemoryMB = max(want, roundUp(float64(c.MemoryMB)*1.25, memoryStep))
		g.MemoryWhy = fmt.Sprintf("%d of %d jobs ran out of memory", s.OOMJobs, s.Jobs)
	case math.Abs(float64(want-c.MemoryMB)) < max(memoryStep, float64(c.MemoryMB)/10):
		g.MemoryWhy = fmt.Sprintf("fits: 95%% of jobs stay below %d MB, the highest took %d MB", int(m.P95), int(m.Max))
	case want > c.MemoryMB:
		g.MemoryMB = want
		g.MemoryWhy = fmt.Sprintf("tight: 95%% of jobs take up to %d MB, the highest %d MB", int(m.P95), int(m.Max))
	default:
		g.MemoryMB = want
		g.MemoryWhy = fmt.Sprintf("95%% of jobs stay below %d MB, the highest took %d MB", int(m.P95), int(m.Max))
	}

	cpus := c.CPUs
	if cpus <= 0 {
		cpus = float64(c.Weight)
	}
	need := s.CPUMean.P90
	if !c.Burst {
		need = max(need, s.CPUMax.P90)
	}
	w := max(1, int(math.Ceil(need-0.25)))
	switch {
	case !c.Burst && s.CPUMax.P90 >= 0.9*cpus:
		w = max(w, c.Weight)
		g.WeightWhy = fmt.Sprintf("the runners use their whole limit of %s cores; burst would let them use idle cores", trim(cpus))
	case w == c.Weight:
		g.WeightWhy = fmt.Sprintf("fits: jobs use %s cores on the mean, up to %s", trim(s.CPUMean.P90), trim(s.CPUMax.P90))
	case c.Burst:
		g.WeightWhy = fmt.Sprintf("jobs use %s cores on the mean (90%% of jobs); burst lets them take idle cores beyond it", trim(s.CPUMean.P90))
	default:
		g.WeightWhy = fmt.Sprintf("jobs use up to %s cores (90%% of jobs)", trim(s.CPUMax.P90))
	}
	g.Weight = w
	return g
}

func roundUp(v float64, step int) int {
	return max(step, int(math.Ceil(v/float64(step)))*step)
}

func trim(f float64) string { return strings.TrimSuffix(fmt.Sprintf("%.1f", f), ".0") }
