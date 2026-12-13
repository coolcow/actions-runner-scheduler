package plan

import (
	"math/rand"
	"sort"
	"testing"
	"time"
)

// A day of jobs on one busy host, shaped like a real one: bursts of short checks per push, a PR
// smoke, E2E chains, and a second repository whose pushes bring two long jobs. The simulation
// checks the rules, not the exact numbers.

type simJob struct {
	class    string
	arrive   time.Duration
	duration time.Duration
	start    time.Duration
	started  bool
	done     bool
	// away: GitHub took the waiting job back for this step (simulate with takeBack).
	away bool
}

func simClasses() []Class {
	return []Class{
		{Name: "smoke", Weight: 3, Priority: 3, Max: 1},
		{Name: "e2e", Weight: 4, Priority: 4, Max: 1},
		{Name: "check", Weight: 1, Priority: 6, AgingStep: 15 * time.Minute},
		{Name: "docs", Weight: 2, Priority: 6, AgingStep: 15 * time.Minute},
	}
}

func simTrace(seed int64) []*simJob {
	r := rand.New(rand.NewSource(seed))
	var jobs []*simJob
	add := func(c string, at, d time.Duration) { jobs = append(jobs, &simJob{class: c, arrive: at, duration: d}) }
	for at := time.Duration(0); at < 24*time.Hour; at += time.Duration(10+r.Intn(30)) * time.Minute {
		for i := 0; i < 6+r.Intn(10); i++ {
			add("check", at, time.Duration(30+r.Intn(400))*time.Second)
		}
		if r.Intn(2) == 0 {
			add("smoke", at, time.Duration(4+r.Intn(4))*time.Minute)
		}
	}
	for at := 2 * time.Hour; at < 24*time.Hour; at += time.Duration(90+r.Intn(120)) * time.Minute {
		for i := 0; i < 3; i++ {
			add("e2e", at, time.Duration(15+r.Intn(15))*time.Minute)
		}
	}
	for at := 30 * time.Minute; at < 24*time.Hour; at += time.Duration(40+r.Intn(80)) * time.Minute {
		add("docs", at, time.Duration(14+r.Intn(6))*time.Minute)
		add("docs", at, time.Duration(12+r.Intn(4))*time.Minute)
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].arrive < jobs[j].arrive })
	return jobs
}

// simulate runs one day of the trace through the planner in steps of ten seconds and returns the
// longest wait per class. It fails the test when the budget is exceeded or a job never finishes.
//
// With takeBack, a job that still waits is taken back for one step after every five minutes of
// waiting, as GitHub does: for that step it is not assigned but expected. The class must keep its
// place then: either room for the job stays free, or nothing less urgent starts.
func simulate(t *testing.T, seed int64, takeBack bool) map[string]time.Duration {
	t.Helper()
	const budget = 6
	const step = 10 * time.Second
	classes := simClasses()
	jobs := simTrace(seed)
	maxWait := map[string]time.Duration{}
	base := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

	for now := time.Duration(0); now < 30*time.Hour; now += step {
		used := 0
		var states []ClassState
		for _, c := range classes {
			s := ClassState{Class: c}
			for _, j := range jobs {
				if j.class != c.Name || j.arrive > now || j.done {
					continue
				}
				if j.started && now >= j.start+j.duration {
					j.done = true
					continue
				}
				j.away = takeBack && !j.started && now > j.arrive && (now-j.arrive)%(5*time.Minute) == 0
				switch {
				case j.away:
					s.Expected++
				default:
					s.Assigned++
				}
				if j.started {
					s.Runners++
				} else if s.WaitingSince.IsZero() {
					s.WaitingSince = base.Add(j.arrive)
				}
			}
			used += s.Runners * c.Weight
			states = append(states, s)
		}
		if used > budget {
			t.Fatalf("seed %d: at %v the host uses %d of %d", seed, now, used, budget)
		}
		starts := Decide(Budget{CPU: budget, MemoryMB: 1 << 20}, states, base.Add(now))
		started := map[string]int{}
		for _, st := range starts {
			started[st.Name] = st.Count
			for _, s := range states {
				if s.Name == st.Name {
					used += st.Count * s.Weight
				}
			}
			for n := st.Count; n > 0; {
				found := false
				for _, j := range jobs {
					if j.class == st.Name && !j.started && !j.away && j.arrive <= now {
						j.started, j.start = true, now
						if w := now - j.arrive; w > maxWait[j.class] {
							maxWait[j.class] = w
						}
						n--
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("seed %d: at %v the planner starts a runner of %s for a job that is not there", seed, now, st.Name)
				}
			}
		}
		if used > budget {
			t.Fatalf("seed %d: at %v the starts bring the host to %d of %d", seed, now, used, budget)
		}
		for _, x := range states {
			if x.Expected == 0 || x.Max != 0 && x.Runners+started[x.Name] >= x.Max || used+x.Weight <= budget {
				continue
			}
			for _, y := range states {
				if started[y.Name] > 0 && effectivePriority(y, base.Add(now)) > effectivePriority(x, base.Add(now)) {
					t.Fatalf("seed %d: at %v %s starts %d runners while the job of %s is taken back for a moment and has no room left",
						seed, now, y.Name, started[y.Name], x.Name)
				}
			}
		}
	}
	for _, j := range jobs {
		if !j.done {
			t.Fatalf("seed %d: job of class %s arriving at %v never finished", seed, j.class, j.arrive)
		}
	}
	return maxWait
}

var simLimits = map[string]time.Duration{"smoke": 45 * time.Minute, "e2e": 2 * time.Hour, "check": 2 * time.Hour, "docs": 2 * time.Hour}

func TestSimulationKeepsBudgetAndBoundsWaiting(t *testing.T) {
	for seed := int64(1); seed <= 8; seed++ {
		maxWait := simulate(t, seed, false)
		if seed == 1 {
			t.Logf("longest wait per class: %v", maxWait)
		}
		for c, w := range maxWait {
			if w > simLimits[c] {
				t.Errorf("seed %d: class %s waited %v, more than %v", seed, c, w, simLimits[c])
			}
		}
	}
}

// The same days with GitHub taking waiting jobs back for a moment every five minutes: no class
// loses its place by it, and nobody waits longer than the limits.
func TestSimulationKeepsThePlaceOfJobsTakenBack(t *testing.T) {
	for seed := int64(1); seed <= 8; seed++ {
		maxWait := simulate(t, seed, true)
		if seed == 1 {
			t.Logf("longest wait per class: %v", maxWait)
		}
		for c, w := range maxWait {
			if w > simLimits[c] {
				t.Errorf("seed %d: class %s waited %v, more than %v", seed, c, w, simLimits[c])
			}
		}
	}
}
