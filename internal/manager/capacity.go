package manager

import (
	"slices"

	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/plan"
)

// JobCapacity is how many jobs of a class this host can hold right now: the jobs it already has
// plus the runners it would start at once for more. The listener reports it to GitHub (the
// scale set's maximum capacity), so GitHub offers a job to a host only when the host can start
// it, and another host with the same class gets it instead of it waiting here. The one exception
// is a single job of the most urgent class that does not fit only because less urgent runners use
// the budget: it waits here and reserves the budget that frees up (waitsFirst).
func (m *Manager) JobCapacity(class string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.classes[class]
	if !ok {
		return 0
	}
	start, wait, _ := m.room(s)
	return min(s.assigned+start+wait, m.maxRunners(s.cfg))
}

// room is how many more jobs of a class the host takes now: start, those it would start at once,
// and wait, one more that would wait here for budget it keeps free (waitsFirst). idle is the part
// of start that the class's idle runners take: they start a job the moment it comes. The caller
// holds m.mu.
func (m *Manager) room(s *classState) (start, wait, idle int) {
	if m.now().Before(s.retryAt) || !m.host.Schedule.Open(m.now()) {
		// Backing off after failed starts, or outside the host's schedule: take no more jobs,
		// other hosts may run them. The jobs already here keep their runners.
		return 0, 0, 0
	}
	states := m.planStates()
	i := slices.Index(m.order, s.cfg.Name)
	idle = states[i].Idle()
	// The idle runners of the other classes give their room up to a job that needs it, so it
	// counts as free; warm runners yet to start do not take any.
	for j := range states {
		if j != i {
			states[j].Runners -= states[j].Idle()
		}
		states[j].Warm = 0
	}
	// While another class runs exclusively, or this one is paused, its idle runners take no job.
	blocked := states[i].Paused
	for j, o := range states {
		if j != i && !states[i].Exclusive && o.Exclusive && !o.Paused &&
			(o.Waiting() > 0 || o.Expected > 0 || min(o.Runners, o.Assigned) > 0) {
			blocked = true
		}
	}
	if blocked {
		idle = 0
	}
	starts := func(states []plan.ClassState) int {
		for _, st := range plan.Decide(m.budget, states, m.now()) {
			if st.Name == s.cfg.Name {
				return st.Count
			}
		}
		return 0
	}
	base := starts(states)
	probe := slices.Clone(states)
	probe[i].Assigned += m.maxRunners(s.cfg)
	more := starts(probe) - base
	if more == 0 && idle == 0 && s.waiting() == 0 && m.waitsFirst(states, i, m.Coordinated[s.cfg.Name]) {
		// Take one job to wait here: the planner sees it and keeps freed budget for it, so a big
		// job is not overtaken forever by smaller ones that always fit (docs/how-it-works.md,
		// reservation).
		return 0, 1, 0
	}
	return idle + more, 0, idle
}

// Room is what a coordinated host tells the coordinator about one class.
type Room struct {
	Class string
	// Priority is the class's priority here now, with overrides.
	Priority int
	// Start is how many more jobs the host would start at once, Wait whether one more would wait
	// here for budget it keeps free.
	Start, Wait int
	// Idle is the part of Start that idle runners of the class take at once (warm runners).
	Idle int
	// Stuck is how many of its jobs wait here without a runner coming: the planner holds them.
	Stuck int
	// Busy names the runners of the class that have a job.
	Busy []string
}

// Rooms tells the room of the named classes the host offers.
func (m *Manager) Rooms(classes []string) []Room {
	m.mu.Lock()
	defer m.mu.Unlock()
	active := m.overrides.Active(m.now())
	var out []Room
	for _, n := range classes {
		s, ok := m.classes[n]
		if !ok {
			continue
		}
		start, wait, idle := m.room(s)
		limit := max(0, m.maxRunners(s.cfg)-s.assigned)
		start = min(start, limit)
		wait = min(wait, limit-start)
		pc, _ := override.Apply(s.cfg.PlanClass(), override.RepoOf(s.cfg.Repo), m.host.Name, active)
		r := Room{Class: n, Priority: pc.Priority, Start: start, Wait: wait, Idle: min(idle, start)}
		if s.hold != nil || m.now().Before(s.retryAt) {
			r.Stuck = s.waiting()
		}
		for name, rn := range s.runners {
			if rn.busy {
				r.Busy = append(r.Busy, name)
			}
		}
		slices.Sort(r.Busy)
		out = append(out, r)
	}
	return out
}

// waitsFirst reports whether one more job of class i should wait here: it would be the class the
// host keeps its freed budget for (the most urgent one that does not fit now), and it would fit
// once the runners of less urgent classes finish. A class that is only short of room because of
// equally or more urgent runners (or other containers) takes no job to wait, so another host with
// the same class can run it.
//
// A coordinated class (coordinated) waits whenever it is the class the host keeps its freed
// budget for: the coordinator gives it a job to wait only when no node would start it at once,
// and moves the job when one would. Without that, a big class beside equally urgent small ones
// never took a job, so it never reserved, and the small jobs took every core that freed up.
func (m *Manager) waitsFirst(states []plan.ClassState, i int, coordinated bool) bool {
	c := states[i].Class
	probe := slices.Clone(states)
	probe[i].Assigned++
	effective := 0
	held := false
	for _, h := range plan.Explain(m.budget, probe, m.now()).Holds {
		if h.Name == c.Name {
			held, effective = h.Reason == plan.ReasonBudget, h.Effective
		}
	}
	if !held {
		return false
	}
	if coordinated {
		return c.Weight <= m.budget.CPU && c.MemoryMB <= m.budget.MemoryMB
	}
	cpu, mem := m.budget.CPU, m.budget.MemoryMB
	for _, s := range states {
		if s.Priority <= effective {
			cpu -= s.Runners * s.Weight
			mem -= s.Runners * s.MemoryMB
		}
	}
	return c.Weight <= cpu && c.MemoryMB <= mem
}
