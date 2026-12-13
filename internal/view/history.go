package view

import (
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/manager"
)

// The overview keeps the load of every host for HistoryKeep, one sample per HistoryStep, in
// memory only: a restart of the page starts the graphs anew.
const (
	HistoryStep = time.Minute
	HistoryKeep = 24 * time.Hour
	// historyPoints bounds the points per host in one answer; longer windows average more
	// samples into one point.
	historyPoints = 360
)

// Sample is a host's load over one step, averaged over the reports in it.
type Sample struct {
	// Time is the start of the step in Unix seconds.
	Time int64 `json:"t"`
	// CPU is what the runners use (measured, in cores), CPUReserved their limits together and
	// CPUBudget what the host offers; the same for memory in MB.
	CPU              float64 `json:"cpu"`
	CPUReserved      float64 `json:"cpuRes"`
	CPUBudget        float64 `json:"cpuBud"`
	MemoryMB         float64 `json:"mem"`
	MemoryReservedMB float64 `json:"memRes"`
	MemoryBudgetMB   float64 `json:"memBud"`
	// Running and Waiting are jobs.
	Running float64 `json:"run"`
	Waiting float64 `json:"wait"`
	// Busy is per class the runners with a job (averaged like the rest); Done and Failed are per
	// class the jobs that ended in the step, and those of them that failed (added up, not
	// averaged). A class without any is left out.
	Busy   map[string]float64 `json:"busy,omitempty"`
	Done   map[string]float64 `json:"done,omitempty"`
	Failed map[string]float64 `json:"failed,omitempty"`
}

// History is the JSON answer of GET /api/history: per host its samples, oldest first, one per
// Step seconds; a step without a report is missing.
type History struct {
	Step  int                 `json:"step"`
	Hosts map[string][]Sample `json:"hosts"`
}

// HistorySource yields the load over the last window.
type HistorySource interface {
	History(window time.Duration) History
}

// sampleOf measures one report.
func sampleOf(st *manager.State, t time.Time) Sample {
	s := Sample{Time: t.Truncate(HistoryStep).Unix(),
		CPUReserved: float64(st.Used.CPU), CPUBudget: float64(st.Budget.CPU),
		MemoryReservedMB: float64(st.Used.MemoryMB), MemoryBudgetMB: float64(st.Budget.MemoryMB)}
	for _, c := range st.Classes {
		if c.Busy > 0 {
			if s.Busy == nil {
				s.Busy = map[string]float64{}
			}
			s.Busy[c.Name] += float64(c.Busy)
		}
		s.Running += float64(c.Busy)
		s.Waiting += float64(c.Waiting)
		for _, r := range c.RunnerList {
			if r.Usage != nil {
				s.CPU += r.Usage.CPUPercent / 100
				s.MemoryMB += float64(r.Usage.MemoryMB)
			}
		}
	}
	return s
}

// series holds the samples of one host and how many reports the newest one averages.
type series struct {
	samples []Sample
	n       int
	// counted is the time of the newest event already counted in Done and Failed; a report
	// repeats the events it sent before.
	counted time.Time
}

// ended counts the jobs that ended after s.counted, per class, from a report's events. The
// first report after a start of the overview counts none: its events happened before.
func (s *series) ended(st *manager.State, x *Sample) {
	first := s.counted.IsZero()
	for _, e := range st.Events {
		if !e.Time.After(s.counted) {
			continue
		}
		if !first && e.Kind == "job-finish" {
			if x.Done == nil {
				x.Done = map[string]float64{}
			}
			x.Done[e.Class]++
			if r := strings.ToLower(e.Result); r == "failed" || r == "failure" {
				if x.Failed == nil {
					x.Failed = map[string]float64{}
				}
				x.Failed[e.Class]++
			}
		}
	}
	for _, e := range st.Events {
		if e.Time.After(s.counted) {
			s.counted = e.Time
		}
	}
	if first && s.counted.IsZero() {
		s.counted = time.Unix(1, 0) // started: from now on every ended job counts
	}
}

// add folds a report taken at t into the series and drops what is older than HistoryKeep.
func (s *series) add(st *manager.State, t time.Time) {
	x := sampleOf(st, t)
	s.ended(st, &x)
	if k := len(s.samples) - 1; k >= 0 && s.samples[k].Time == x.Time {
		s.n++
		s.samples[k] = mix(s.samples[k], x, 1/float64(s.n))
	} else {
		s.samples, s.n = append(s.samples, x), 1
	}
	cut := t.Add(-HistoryKeep).Unix()
	i := 0
	for i < len(s.samples) && s.samples[i].Time < cut {
		i++
	}
	if i > 0 {
		s.samples = append(s.samples[:0:0], s.samples[i:]...)
	}
}

// mix moves a towards b by the share w (a running average); the ended jobs add up.
func mix(a, b Sample, w float64) Sample {
	m := func(x, y float64) float64 { return x + (y-x)*w }
	return Sample{Time: a.Time, CPU: m(a.CPU, b.CPU), CPUReserved: m(a.CPUReserved, b.CPUReserved),
		CPUBudget: m(a.CPUBudget, b.CPUBudget), MemoryMB: m(a.MemoryMB, b.MemoryMB),
		MemoryReservedMB: m(a.MemoryReservedMB, b.MemoryReservedMB), MemoryBudgetMB: m(a.MemoryBudgetMB, b.MemoryBudgetMB),
		Running: m(a.Running, b.Running), Waiting: m(a.Waiting, b.Waiting),
		Busy: mixMap(a.Busy, b.Busy, m), Done: mixMap(a.Done, b.Done, sum), Failed: mixMap(a.Failed, b.Failed, sum)}
}

func sum(x, y float64) float64 { return x + y }

// mixMap combines two maps of classes with f; a class missing in one counts as 0 there.
func mixMap(a, b map[string]float64, f func(x, y float64) float64) map[string]float64 {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]float64, max(len(a), len(b)))
	for k, v := range a {
		out[k] = f(v, b[k])
	}
	for k, v := range b {
		if _, ok := a[k]; !ok {
			out[k] = f(0, v)
		}
	}
	for k, v := range out {
		if v == 0 {
			delete(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// historyStep is the step of an answer for window: one minute, or more so that the window has
// at most historyPoints points.
func historyStep(window time.Duration) time.Duration {
	step := HistoryStep
	for window/step > historyPoints {
		step += HistoryStep
	}
	return step
}

// downsample averages the samples since `since` into steps of step, aligned to Unix time so the
// points of different hosts line up.
func downsample(in []Sample, since time.Time, step time.Duration) []Sample {
	out := []Sample{}
	sec := int64(step / time.Second)
	n := 0
	for _, s := range in {
		if s.Time < since.Unix() {
			continue
		}
		s.Time -= s.Time % sec
		if k := len(out) - 1; k >= 0 && out[k].Time == s.Time {
			n++
			out[k] = mix(out[k], s, 1/float64(n))
			continue
		}
		out, n = append(out, s), 1
	}
	for i := range out {
		out[i] = rounded(out[i])
	}
	return out
}

func rounded(s Sample) Sample {
	r := func(v float64) float64 { return math.Round(v*100) / 100 }
	return Sample{Time: s.Time, CPU: r(s.CPU), CPUReserved: r(s.CPUReserved), CPUBudget: r(s.CPUBudget),
		MemoryMB: math.Round(s.MemoryMB), MemoryReservedMB: math.Round(s.MemoryReservedMB),
		MemoryBudgetMB: math.Round(s.MemoryBudgetMB), Running: r(s.Running), Waiting: r(s.Waiting),
		Busy: mixMap(s.Busy, nil, func(x, _ float64) float64 { return r(x) }), Done: s.Done, Failed: s.Failed}
}

// History returns the load of the known hosts over the last window (at most HistoryKeep).
func (r *Registry) History(window time.Duration) History {
	window = min(max(window, HistoryStep), HistoryKeep)
	step := historyStep(window)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forget()
	since := r.now().Add(-window)
	h := History{Step: int(step / time.Second), Hosts: map[string][]Sample{}}
	for n, host := range r.hosts {
		h.Hosts[n] = downsample(host.load.samples, since, step)
	}
	return h
}

// serveHistory answers GET /api/history?hours=N (1 to 24, default 1). With since=T (Unix
// seconds, the start of a point the page has) it answers only the points from T on: the page
// replaces its newest point and appends the rest.
func serveHistory(src HistorySource) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		hours, err := strconv.Atoi(q.Get("hours"))
		if err != nil || hours < 1 {
			hours = 1
		}
		hours = min(hours, int(HistoryKeep/time.Hour))
		h := src.History(time.Duration(hours) * time.Hour)
		if since, err := strconv.ParseInt(q.Get("since"), 10, 64); err == nil {
			for n, pts := range h.Hosts {
				i := sort.Search(len(pts), func(i int) bool { return pts[i].Time >= since })
				h.Hosts[n] = pts[i:]
			}
		}
		writeJSON(w, h)
	}
}
