// Package plan decides which runners a host starts next. It is a pure function of the host's
// state, so the scheduling rules can be tested and simulated without GitHub or Docker.
//
// Rules (README.md):
//
//   - Budget: the CPU weights and the memory of all runners on the host (starting, idle or busy)
//     never exceed the host budget. A job that does not fit waits in the GitHub queue, where the time does not
//     count against its timeout-minutes, instead of starving next to other jobs.
//   - Priority: a smaller number starts first.
//   - Aging: every AgingStep a class waits, its effective priority improves by one, so a low
//     priority class (e.g. another project) cannot starve for good.
//   - Reservation: when the most urgent waiting class does not fit, nothing behind it starts
//     either, so a big job (E2E) is not overtaken forever by a stream of small ones.
//   - Pause: a paused class starts nothing and reserves nothing; its waiting jobs stay queued.
//   - Exclusive: while a class marked exclusive (a release) has demand or runners, no other
//     class starts. Runners already busy finish their job; nothing is ever stopped.
//   - Expected: a job GitHub took back a moment ago and will probably assign again starts no
//     runner, but its class keeps its place for it: the room it needs stays free, and what does
//     not fit is reserved as for a waiting job.
//   - Warm: a class may keep a few idle runners started ahead of its jobs, so a job starts at
//     once. They take only room no waiting job needs: they start when nothing waits for room and
//     no exclusive class runs, and they give their room up again (Decision.Retire) to a waiting
//     job of any class, to an exclusive class, and to load that shrank the budget.
package plan

import (
	"slices"
	"sort"
	"time"
)

// Class is one kind of job (one runner scale set) on a host.
type Class struct {
	Name      string
	Weight    int // CPU units one runner of this class may use
	MemoryMB  int // memory one runner of this class may use
	Priority  int // smaller starts first
	Max       int // at most this many runners at once; 0 = only the budget limits
	Exclusive bool
	// Paused classes start no new runner (an override); their runners finish their jobs.
	Paused bool
	// AgingStep is the waiting time after which the class gains one priority level; 0 = no aging.
	AgingStep time.Duration
	// Warm is how many idle runners the class keeps started for jobs to come; 0 = none.
	Warm int
}

// ClassState is what the host knows about one class right now.
type ClassState struct {
	Class
	// Assigned is the number of jobs GitHub assigned to the scale set (waiting plus running).
	Assigned int
	// Runners is the number of runners of this class on the host (starting, idle or busy).
	Runners int
	// Expected is the number of jobs GitHub took back from this host a moment ago and will
	// probably assign again (it does that to a job that waited about five minutes for room, and
	// offers it anew half a second later). They are not in Assigned and start no runner, but the
	// class keeps its place for them, so nothing less urgent takes their room in between.
	Expected int
	// WaitingSince is when the oldest job without a runner started waiting; zero when none waits.
	WaitingSince time.Time
	// Leaving is the number of idle runners already on their way out (Decision.Retire): they
	// still count against the budget, but no longer as idle.
	Leaving int
}

// Waiting is the number of assigned jobs that have no runner yet.
func (s ClassState) Waiting() int {
	if w := s.Assigned - s.Runners; w > 0 {
		return w
	}
	return 0
}

// Idle is the number of runners beyond the assigned jobs that are not on their way out: warm
// runners, and runners whose job went away before they took it.
func (s ClassState) Idle() int {
	return max(0, s.Runners-s.Leaving-s.Assigned)
}

// Budget is what the runners of a host may use together.
type Budget struct {
	CPU      int `json:"cpu"`
	MemoryMB int `json:"memoryMB"`
}

// Start says: start Count runners of class Name.
type Start struct {
	Name  string
	Count int
}

// Hold reasons: why a class with waiting jobs starts no (further) runner.
const (
	// ReasonExclusive: an exclusive class (a release) has demand or runners; Blocker names it.
	ReasonExclusive = "exclusive"
	// ReasonMax: the class already runs its maximum number of runners.
	ReasonMax = "max"
	// ReasonBudget: the next runner does not fit into the free CPU or memory of the host.
	ReasonBudget = "budget"
	// ReasonReserved: a more urgent class does not fit and keeps the freed budget; Blocker names it.
	ReasonReserved = "reserved"
	// ReasonPaused: an override pauses the class (or its host).
	ReasonPaused = "paused"
)

// Hold says why class Name leaves Waiting jobs without a runner for now.
type Hold struct {
	Name    string `json:"name"`
	Waiting int    `json:"waiting"`
	// Effective is the priority after aging that ordered the queue.
	Effective int    `json:"effective"`
	Reason    string `json:"reason"`
	// Blocker is the class that holds this one back (exclusive, reserved).
	Blocker string `json:"blocker,omitempty"`
	// Free is the budget left when the class was considered; Need is what one runner takes.
	Free Budget `json:"free"`
	Need Budget `json:"need"`
}

// Decision is the outcome of one planning round: what starts and why the rest waits.
type Decision struct {
	Starts []Start
	Holds  []Hold
	// Warm are idle runners to start ahead of jobs, with room no waiting job needs.
	Warm []Start
	// Retire are idle runners to remove now: their room is needed by a waiting job, by an
	// exclusive class, or because the budget shrank below what the runners take. Only idle
	// runners are meant; one that took a job in the meantime stays.
	Retire []Retire
}

// Retire says: remove Count idle runners of class Name, for Reason.
type Retire struct {
	Name  string
	Count int
	// Reason is RetireBudget, RetireExclusive or RetireRoom; For names the class that needs the
	// room (exclusive, room).
	Reason string
	For    string
}

// Reasons to retire idle runners.
const (
	// RetireBudget: the budget shrank below what the runners take (load beside them).
	RetireBudget = "budget"
	// RetireExclusive: an exclusive class runs alone.
	RetireExclusive = "exclusive"
	// RetireRoom: a waiting job of another class fits once they are gone.
	RetireRoom = "room"
)

// Decide returns the runners to start now.
func Decide(budget Budget, states []ClassState, now time.Time) []Start {
	return Explain(budget, states, now).Starts
}

// Explain plans like Decide and also gives, for every class that keeps waiting jobs, the reason.
func Explain(budget Budget, states []ClassState, now time.Time) Decision {
	used, usedMem := 0, 0
	for _, s := range states {
		used += s.Runners * s.Weight
		usedMem += s.Runners * s.MemoryMB
	}
	// kept is the room held free for expected jobs, on top of what the runners use; keptBy is the
	// first class that keeps some.
	kept, keptMem, keptBy := 0, 0, ""
	fits := func(s ClassState) bool {
		return used+kept+s.Weight <= budget.CPU && usedMem+keptMem+s.MemoryMB <= budget.MemoryMB
	}
	fitsWithoutKept := func(s ClassState) bool {
		return used+s.Weight <= budget.CPU && usedMem+s.MemoryMB <= budget.MemoryMB
	}
	free := func() Budget {
		return Budget{CPU: budget.CPU - used - kept, MemoryMB: budget.MemoryMB - usedMem - keptMem}
	}
	need := func(s ClassState) Budget { return Budget{CPU: s.Weight, MemoryMB: s.MemoryMB} }
	// demand: the class has jobs without a runner, here or on their way back.
	demand := func(s ClassState) bool { return !s.Paused && (s.Waiting() > 0 || s.Expected > 0) }

	// An exclusive class counts while it has demand or runners with a job; its own idle runners
	// do not make it exclusive.
	exclusive := ""
	for _, s := range states {
		if s.Exclusive && (demand(s) || min(s.Runners, s.Assigned) > 0) && exclusive == "" {
			exclusive = s.Name
		}
	}

	var d Decision
	// idle is what each class has idle and keeps in this round; freed is the room of the idle
	// runners retired in this round, free once they are gone.
	idle := map[string]int{}
	for _, s := range states {
		if n := s.Idle(); n > 0 {
			idle[s.Name] = n
		}
	}
	// Runners already on their way out free their room too.
	freed, freedMem := 0, 0
	for _, s := range states {
		freed += s.Leaving * s.Weight
		freedMem += s.Leaving * s.MemoryMB
	}
	retire := func(s ClassState, n int, reason, of string) {
		idle[s.Name] -= n
		freed += n * s.Weight
		freedMem += n * s.MemoryMB
		for i, r := range d.Retire {
			if r.Name == s.Name && r.Reason == reason && r.For == of {
				d.Retire[i].Count += n
				return
			}
		}
		d.Retire = append(d.Retire, Retire{Name: s.Name, Count: n, Reason: reason, For: of})
	}
	// donors give idle runners up, the least urgent class first.
	donors := slices.Clone(states)
	sort.SliceStable(donors, func(i, j int) bool {
		if donors[i].Priority != donors[j].Priority {
			return donors[i].Priority > donors[j].Priority
		}
		return donors[i].Name > donors[j].Name
	})
	// The budget shrank below what the runners take (load beside them grew): idle runners go.
	for _, s := range donors {
		for idle[s.Name] > 0 && (used-freed > budget.CPU || usedMem-freedMem > budget.MemoryMB) {
			retire(s, 1, RetireBudget, "")
		}
	}
	// An exclusive class runs alone: idle runners of the others go.
	if exclusive != "" {
		for _, s := range donors {
			if !s.Exclusive && idle[s.Name] > 0 {
				retire(s, idle[s.Name], RetireExclusive, exclusive)
			}
		}
	}
	// reclaim retires idle runners of other classes, the least urgent first, so that up to n more
	// runners of s fit once they are gone. It retires nothing for a runner that would not fit
	// even then.
	reclaim := func(s ClassState, n int) {
		claimed, claimedMem := 0, 0
		for ; n > 0; n-- {
			take := map[string]int{}
			cpu, mem := 0, 0
			fitsThen := func() bool {
				return used-freed-cpu+claimed+kept+s.Weight <= budget.CPU &&
					usedMem-freedMem-mem+claimedMem+keptMem+s.MemoryMB <= budget.MemoryMB
			}
			for _, d := range donors {
				for d.Name != s.Name && idle[d.Name]-take[d.Name] > 0 && !fitsThen() {
					take[d.Name]++
					cpu += d.Weight
					mem += d.MemoryMB
				}
			}
			if !fitsThen() {
				return
			}
			for _, d := range donors {
				if take[d.Name] > 0 {
					retire(d, take[d.Name], RetireRoom, s.Name)
				}
			}
			claimed += s.Weight
			claimedMem += s.MemoryMB
		}
	}

	type candidate struct {
		state     ClassState
		effective int
	}
	var queue []candidate
	for _, s := range states {
		if s.Paused {
			if s.Waiting() > 0 {
				d.Holds = append(d.Holds, Hold{Name: s.Name, Waiting: s.Waiting(), Effective: effectivePriority(s, now),
					Reason: ReasonPaused, Need: need(s)})
			}
			continue
		}
		if !demand(s) {
			continue
		}
		if exclusive != "" && !s.Exclusive {
			if s.Waiting() > 0 {
				d.Holds = append(d.Holds, Hold{Name: s.Name, Waiting: s.Waiting(), Effective: effectivePriority(s, now),
					Reason: ReasonExclusive, Blocker: exclusive, Need: need(s)})
			}
			continue
		}
		queue = append(queue, candidate{s, effectivePriority(s, now)})
	}
	sort.SliceStable(queue, func(i, j int) bool {
		a, b := queue[i], queue[j]
		if a.effective != b.effective {
			return a.effective < b.effective
		}
		if !a.state.WaitingSince.Equal(b.state.WaitingSince) {
			return waitedLonger(a.state.WaitingSince, b.state.WaitingSince)
		}
		return a.state.Name < b.state.Name
	})

	reservedBy := ""
	for _, c := range queue {
		s := c.state
		if reservedBy != "" {
			if s.Waiting() > 0 {
				d.Holds = append(d.Holds, Hold{Name: s.Name, Waiting: s.Waiting(), Effective: c.effective,
					Reason: ReasonReserved, Blocker: reservedBy, Free: free(), Need: need(s)})
			}
			continue
		}
		n := 0
		for n < s.Waiting() && (s.Max == 0 || s.Runners+n < s.Max) && fits(s) {
			used += s.Weight
			usedMem += s.MemoryMB
			n++
		}
		if n > 0 {
			d.Starts = append(d.Starts, Start{Name: s.Name, Count: n})
		}
		if left := s.Waiting() - n; left > 0 {
			h := Hold{Name: s.Name, Waiting: left, Effective: c.effective, Free: free(), Need: need(s)}
			switch {
			case s.Max != 0 && s.Runners+n >= s.Max:
				h.Reason = ReasonMax
			case keptBy != "" && fitsWithoutKept(s):
				// Only the room kept for the jobs keptBy expects back is in the way.
				h.Reason, h.Blocker = ReasonReserved, keptBy
				reservedBy = keptBy
			default:
				// Reservation: keep the freed budget for this class, and free what idle runners
				// of other classes hold for it.
				h.Reason = ReasonBudget
				reservedBy = s.Name
				units := left
				if s.Max != 0 {
					units = min(units, s.Max-s.Runners-n)
				}
				reclaim(s, units)
			}
			d.Holds = append(d.Holds, h)
			continue
		}
		// The place of the jobs GitHub took back: the room they fit into stays free, and what does
		// not fit is reserved, so they find their place again when they return.
		for e := 0; e < s.Expected && (s.Max == 0 || s.Runners+n+e < s.Max); e++ {
			if !fits(s) {
				reservedBy = s.Name
				break
			}
			kept += s.Weight
			keptMem += s.MemoryMB
			if keptBy == "" {
				keptBy = s.Name
			}
		}
	}
	// Warm runners take only room nothing waits for, the most urgent class first.
	if exclusive == "" && reservedBy == "" {
		warm := slices.Clone(states)
		sort.SliceStable(warm, func(i, j int) bool {
			if warm[i].Priority != warm[j].Priority {
				return warm[i].Priority < warm[j].Priority
			}
			return warm[i].Name < warm[j].Name
		})
		started := map[string]int{}
		for _, st := range d.Starts {
			started[st.Name] += st.Count
		}
		for _, s := range warm {
			if s.Paused || s.Warm <= 0 {
				continue
			}
			n := 0
			for idle[s.Name]+n < s.Warm && (s.Max == 0 || s.Runners+started[s.Name]+n < s.Max) && fits(s) {
				used += s.Weight
				usedMem += s.MemoryMB
				n++
			}
			if n > 0 {
				d.Warm = append(d.Warm, Start{Name: s.Name, Count: n})
			}
		}
	}
	return d
}

func effectivePriority(s ClassState, now time.Time) int {
	p := s.Priority
	if s.AgingStep > 0 && !s.WaitingSince.IsZero() && now.After(s.WaitingSince) {
		p -= int(now.Sub(s.WaitingSince) / s.AgingStep)
	}
	return p
}

// waitedLonger reports whether a started waiting before b; an unknown start (zero) counts as
// the most recent.
func waitedLonger(a, b time.Time) bool {
	switch {
	case a.IsZero():
		return false
	case b.IsZero():
		return true
	default:
		return a.Before(b)
	}
}
