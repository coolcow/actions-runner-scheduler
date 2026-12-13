package dispatch

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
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
	// Idle is the part of Start that warm runners take at once.
	Idle  int
	Stuck int
	// Weight is how much the coordinator prefers the machine for the class: its measured speed
	// against the other machines' times its preference factor (1 is average, 0 a reserve).
	Weight float64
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
//     at once first, and one with a warm runner waiting for it before all. Among those, the highest weight times free starts wins, so a fast machine
//     gets the job while it has room, and a busy fast one loses to an idle slow one. Among
//     machines that would only let it wait, the one with the most room wins.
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
			if best == nil || better(s.Place, best.Place) {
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
		best.Idle = max(0, best.Idle-1)
		for _, s := range slots {
			if s.Machine == best.Machine && s.Class != best.Class {
				s.left = false
			}
		}
	}
	return moves
}

// warm reports whether a warm runner of the place takes a job at once. A reserve (weight 0)
// keeps its warm runners for when no other machine would start the job.
func warm(p Place) bool { return p.Idle > 0 && p.Weight > 0 }

// score is what a machine that starts a job at once offers: its weight times its free starts.
func score(p Place) float64 { return p.Weight * float64(p.Start) }

// better reports whether p is a better place for a job than q.
func better(p, q Place) bool {
	if warm(p) != warm(q) {
		return warm(p)
	}
	if (p.Start > 0) != (q.Start > 0) {
		return p.Start > 0
	}
	if p.Start > 0 && score(p) != score(q) {
		return score(p) > score(q)
	}
	if p.Start != q.Start {
		return p.Start > q.Start
	}
	return p.Room > q.Room
}

// weighted reports whether the weights of a class's places differ, so they had a say.
func weighted[S any](class string, slots []S, of func(S) (Place, bool)) bool {
	first, seen := 0.0, false
	for _, s := range slots {
		p, _ := of(s)
		if p.Class != class {
			continue
		}
		if seen && p.Weight != first {
			return true
		}
		first, seen = p.Weight, true
	}
	return false
}

// num writes a weight or score short: 1.4, 2, 0.75.
func num(f float64) string { return strconv.FormatFloat(math.Round(f*100)/100, 'f', -1, 64) }

// why says why a job goes to the place chosen for it, against the other places of its class.
func why[S any](j Waiting, to Place, prio int, slots []S, of func(S) (Place, bool)) string {
	var b strings.Builder
	switch {
	case j.Machine != "":
		fmt.Fprintf(&b, "%s holds it back, %s starts it at once", j.Machine, to.Machine)
	case warm(to):
		fmt.Fprintf(&b, "%s has a warm runner for it", to.Machine)
	case to.Start > 0:
		fmt.Fprintf(&b, "%s starts it at once", to.Machine)
	default:
		fmt.Fprintf(&b, "%s has room to queue it", to.Machine)
	}
	w := to.Start > 0 && !warm(to) && weighted(j.Class, slots, of)
	if w {
		fmt.Fprintf(&b, " (priority %d; weight %s × %d free = %s)", prio, num(to.Weight), to.Start, num(score(to)))
	} else {
		fmt.Fprintf(&b, " (priority %d)", prio)
	}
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
		case warm(to) && !warm(p):
			others = append(others, p.Machine+" has no warm runner")
		case w && p.Start > 0 && score(p) < score(to):
			others = append(others, fmt.Sprintf("%s scores lower (%s × %d = %s)", p.Machine, num(p.Weight), p.Start, num(score(p))))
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
