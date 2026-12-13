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

func TestAssignWeightDecidesAmongStarts(t *testing.T) {
	// b is faster: with the same free starts, it gets the job.
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "check", Room: 2, Start: 2, Weight: 0.8, Fresh: true},
		{Machine: "b", Class: "check", Room: 2, Start: 2, Weight: 1.2, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignBusyFastNodeLosesToIdleSlowOne(t *testing.T) {
	// a is twice as fast but has one free start left; b has four: 2 × 1 < 1 × 4.
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "check", Room: 1, Start: 1, Weight: 2, Fresh: true},
		{Machine: "b", Class: "check", Room: 4, Start: 4, Weight: 1, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignWeightNeverBeatsAStart(t *testing.T) {
	// a is much faster but would only let the job wait; b starts it now.
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "check", Room: 1, Start: 0, Weight: 5, Fresh: true},
		{Machine: "b", Class: "check", Room: 1, Start: 1, Weight: 0.5, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignWeightZeroIsAReserve(t *testing.T) {
	// a (weight 0) gets jobs only while no other node starts them.
	jobs := []Waiting{
		{Request: 1, Class: "check", QueuedAt: at(0)},
		{Request: 2, Class: "check", QueuedAt: at(1)},
	}
	places := []Place{
		{Machine: "a", Class: "check", Room: 4, Start: 4, Weight: 0, Fresh: true},
		{Machine: "b", Class: "check", Room: 1, Start: 1, Weight: 1, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}, {Request: 2, To: "a"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestAssignFillsByWeightOverSeveralJobs(t *testing.T) {
	// a has weight 2, b weight 1, both three free starts: a scores 6, then 4, then 2 against
	// b's 3, so a takes two jobs and b the third.
	jobs := []Waiting{
		{Request: 1, Class: "check", QueuedAt: at(0)},
		{Request: 2, Class: "check", QueuedAt: at(1)},
		{Request: 3, Class: "check", QueuedAt: at(2)},
	}
	places := []Place{
		{Machine: "a", Class: "check", Room: 3, Start: 3, Weight: 2, Fresh: true},
		{Machine: "b", Class: "check", Room: 3, Start: 3, Weight: 1, Fresh: true},
	}
	want := []Move{{Request: 1, To: "a"}, {Request: 2, To: "a"}, {Request: 3, To: "b"}}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAssignSaysWhyWithWeights(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "check", Priority: 3, Room: 2, Start: 2, Weight: 1.4, Fresh: true},
		{Machine: "b", Class: "check", Priority: 3, Room: 2, Start: 2, Weight: 1, Fresh: true},
		{Machine: "c", Class: "check", Priority: 3, Room: 0, Weight: 2, Fresh: true},
	}
	got := Assign(jobs, places)
	want := "a starts it at once (priority 3; weight 1.4 × 2 free = 2.8); b scores lower (1 × 2 = 2), c is full"
	if len(got) != 1 || got[0].Why != want {
		t.Fatalf("got %+v\nwant %q", got, want)
	}
}

func TestAssignPrefersAWarmRunner(t *testing.T) {
	// b is faster and has more free room, but a has a warm runner waiting: the job starts there at
	// once, and the second job goes by weight again.
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}, {Request: 2, Class: "check", QueuedAt: at(1)}}
	places := []Place{
		{Machine: "a", Class: "check", Room: 2, Start: 2, Idle: 1, Weight: 1, Fresh: true},
		{Machine: "b", Class: "check", Room: 4, Start: 4, Weight: 2, Fresh: true},
	}
	got := Assign(jobs, places)
	if !slices.Equal(noWhy(got), []Move{{Request: 1, To: "a"}, {Request: 2, To: "b"}}) {
		t.Fatalf("got %v", got)
	}
	if got[0].Why != "a has a warm runner for it (priority 0); b has no warm runner" {
		t.Fatalf("why %q", got[0].Why)
	}
}

func TestAssignKeepsAReserveWithAWarmRunnerForLast(t *testing.T) {
	jobs := []Waiting{{Request: 1, Class: "check", QueuedAt: at(0)}}
	places := []Place{
		{Machine: "a", Class: "check", Room: 1, Start: 1, Idle: 1, Weight: 0, Fresh: true},
		{Machine: "b", Class: "check", Room: 3, Start: 3, Weight: 1, Fresh: true},
	}
	if got := Assign(jobs, places); !slices.Equal(noWhy(got), []Move{{Request: 1, To: "b"}}) {
		t.Fatalf("got %v: a reserve gets a job only when no other machine would start it", got)
	}
}
