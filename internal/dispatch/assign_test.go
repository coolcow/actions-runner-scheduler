package dispatch

import (
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func TestAssignGoesWhereThereIsRoom(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "check", Priority: 5, Room: 0, Fresh: true},
		{Machine: "b", Class: "check", Priority: 5, Room: 2, Start: 2, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignPrefersAStartOverAWait(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "e2e", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "e2e", Room: 1, Start: 0, Fresh: true}, // would only wait (reservation)
		{Machine: "b", Class: "e2e", Room: 1, Start: 1, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignMostUrgentClassFirst(t *testing.T) {
	// One machine with room for one job: the urgent class gets it, though its job is younger.
	jobs := []Waiting{
		{Request: 1, Class: "low", QueuedAt: at(0)},
		{Request: 2, Class: "high", QueuedAt: at(5)},
	}
	places := []Place{
		{Machine: "a", Class: "low", Priority: 9, Room: 1, Start: 1, Fresh: true},
		{Machine: "a", Class: "high", Priority: 1, Room: 1, Start: 1, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 2, To: "a"}}) {
		t.Fatalf("got %v, want only the urgent job (the machine's room for other classes waits for its next poll)", got)
	}
}

func TestAssignSkipsStaleRoom(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{{Machine: "a", Class: "check", Room: 3, Start: 3, Fresh: false}}
	if got := Assign(jobs, places); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestAssignSeveralOfOneClassToOneMachine(t *testing.T) {
	jobs := []Waiting{
		{Request: 1, Class: "check", QueuedAt: at(0)},
		{Request: 2, Class: "check", QueuedAt: at(1)},
		{Request: 3, Class: "check", QueuedAt: at(2)},
	}
	places := []Place{{Machine: "a", Class: "check", Room: 2, Start: 2, Fresh: true}}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "a"}, {Request: 2, To: "a"}}) {
		t.Fatalf("got %v, want the two oldest", got)
	}
}

func TestAssignMovesAStuckJob(t *testing.T) {
	// a holds two jobs back; b starts one at once, c could only let one wait.
	jobs := []Waiting{
		{Request: 1, Class: "e2e", QueuedAt: at(0), Machine: "a"},
		{Request: 2, Class: "e2e", QueuedAt: at(1), Machine: "a"},
	}
	places := []Place{
		{Machine: "a", Class: "e2e", Stuck: 2, Fresh: true},
		{Machine: "b", Class: "e2e", Room: 1, Start: 1, Fresh: true},
		{Machine: "c", Class: "e2e", Room: 1, Start: 0, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignLeavesAJobThatIsNotStuck(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "e2e", QueuedAt: at(0), Machine: "a"}}
	places := []Place{
		{Machine: "a", Class: "e2e", Stuck: 0, Fresh: true},
		{Machine: "b", Class: "e2e", Room: 3, Start: 3, Fresh: true},
	}
	if got := Assign(jobs, places); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestAssignClassNoMachineOffersWaits(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "gpu", QueuedAt: at(0)}, {Request: 2, Class: "check", QueuedAt: at(1)}}
	places := []Place{{Machine: "a", Class: "check", Room: 1, Start: 1, Fresh: true}}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 2, To: "a"}}) {
		t.Fatalf("got %v", got)
	}
}

// noWhy drops the reasons, which TestAssignSaysWhy checks.
func noWhy(ms []Move) []Move {
	out := slices.Clone(ms)
	for i := range out {
		out[i].Why = ""
	}
	return out
}

func TestAssignSaysWhy(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}, {Request: 2, Class: "e2e", QueuedAt: at(1), Machine: "a"}}
	places := []Place{
		{Machine: "a", Class: "check", Priority: 1, Room: 0, Fresh: true},
		{Machine: "b", Class: "check", Priority: 1, Room: 2, Start: 2, Fresh: true},
		{Machine: "c", Class: "check", Priority: 1, Room: 1, Start: 0, Fresh: true},
		{Machine: "a", Class: "e2e", Priority: 2, Room: 0, Stuck: 1, Fresh: true},
		{Machine: "c", Class: "e2e", Priority: 2, Room: 1, Start: 1, Fresh: true},
	}
	got := Assign(jobs, places)
	want := []string{
		"b starts it at once (priority 1); a is full, c would let it wait",
		"a holds it back, c starts it at once (priority 2)",
	}
	if len(got) != 2 || got[0].Why != want[0] || got[1].Why != want[1] {
		t.Fatalf("got %+v", got)
	}
}
