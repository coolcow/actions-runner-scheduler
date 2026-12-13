package dispatch

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Waiting is a job of the coordinator without a runner yet.
type Waiting struct {
	Request  int64
	Class    string // Class.Key
	QueuedAt time.Time
	// Machine holds the job, empty while no machine has it.
	Machine string
}

// Place is one class on one machine, as the machine's last poll told it.
type Place struct {
	Machine  string
	Class    string // Class.Key
	Priority int
	Room     int
	Start    int
	Stuck    int
	// Fresh: the machine had applied all news when it told its room. Room of a machine that has
	// not seen its latest jobs yet is not used.
	Fresh bool
}

// Move gives a job to a machine.
type Move struct {
	Request int64
	To      string
	// Why says in words why the job goes there, for the coordinator's journal.
	Why string
}

// Assign decides which machine gets which job. It is a pure function, so the rules can be tested
// without GitHub and machines:
//
//   - The jobs are taken in the order of their class's priority (the most urgent one any machine
//     reports), then of their time in GitHub's queue.
//   - A job no machine has goes to a machine with room for its class, the one that would start it
//     at once first, then the one with the most room.
//   - A job a machine holds back (its planner keeps it waiting: Stuck) moves to another machine
//     that would start it at once. It does not move to a machine that would only let it wait too.
//   - A machine that got a job has no room for other classes until its next poll: the job takes
//     budget the machine shares among its classes, and only the machine knows how much.
func Assign(jobs []Waiting, places []Place) []Move {
	prio := map[string]int{}
	type slot struct {
		Place
		left bool // false once a job of another class went to the machine
	}
	slots := make([]*slot, 0, len(places))
	stuck := map[[2]string]int{} // machine, class -> jobs to move away
	for _, p := range places {
		if q, ok := prio[p.Class]; !ok || p.Priority < q {
			prio[p.Class] = p.Priority
		}
		if p.Fresh {
			slots = append(slots, &slot{Place: p, left: true})
			if p.Stuck > 0 {
				stuck[[2]string{p.Machine, p.Class}] = p.Stuck
			}
		}
	}
	slices.SortFunc(slots, func(a, b *slot) int { return cmp.Compare(a.Machine, b.Machine) })
	order := slices.Clone(jobs)
	slices.SortStableFunc(order, func(a, b Waiting) int {
		pa, oka := prio[a.Class]
		pb, okb := prio[b.Class]
		switch {
		case oka != okb:
			if oka {
				return -1
			}
			return 1
		case pa != pb:
			return cmp.Compare(pa, pb)
		case !a.QueuedAt.Equal(b.QueuedAt):
			return a.QueuedAt.Compare(b.QueuedAt)
		}
		return cmp.Compare(a.Request, b.Request)
	})
	var moves []Move
	for _, j := range order {
		moving := j.Machine != ""
		if moving {
			k := [2]string{j.Machine, j.Class}
			if stuck[k] == 0 {
				continue
			}
		}
		var best *slot
		for _, s := range slots {
			if s.Class != j.Class || !s.left || s.Machine == j.Machine {
				continue
			}
			if moving && s.Start <= 0 || s.Room <= 0 {
				continue
			}
			if best == nil || s.Start > best.Start || s.Start == best.Start && s.Room > best.Room {
				best = s
			}
		}
		if best == nil {
			continue
		}
		moves = append(moves, Move{Request: j.Request, To: best.Machine, Why: why(j, best.Place, prio[j.Class], slots, func(s *slot) (Place, bool) { return s.Place, s.left })})
		if moving {
			stuck[[2]string{j.Machine, j.Class}]--
		}
		best.Room--
		best.Start = max(0, best.Start-1)
		for _, s := range slots {
			if s.Machine == best.Machine && s.Class != best.Class {
				s.left = false
			}
		}
	}
	return moves
}

// why says why a job goes to the place chosen for it, against the other places of its class.
func why[S any](j Waiting, to Place, prio int, slots []S, of func(S) (Place, bool)) string {
	var b strings.Builder
	switch {
	case j.Machine != "":
		fmt.Fprintf(&b, "%s holds it back, %s starts it at once", j.Machine, to.Machine)
	case to.Start > 0:
		fmt.Fprintf(&b, "%s starts it at once", to.Machine)
	default:
		fmt.Fprintf(&b, "%s has room to queue it", to.Machine)
	}
	fmt.Fprintf(&b, " (priority %d)", prio)
	var others []string
	for _, s := range slots {
		p, left := of(s)
		if p.Class != j.Class || p.Machine == to.Machine || p.Machine == j.Machine {
			continue
		}
		switch {
		case !left:
			others = append(others, p.Machine+" just got another job")
		case p.Room <= 0:
			others = append(others, p.Machine+" is full")
		case p.Start < to.Start || p.Start == 0:
			others = append(others, p.Machine+" would let it wait")
		default:
			others = append(others, p.Machine+" has less room")
		}
	}
	if len(others) > 0 {
		b.WriteString("; " + strings.Join(others, ", "))
	}
	return b.String()
}
