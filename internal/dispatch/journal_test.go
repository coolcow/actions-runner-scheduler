package dispatch

import (
	"context"
	"slices"
	"testing"
)

// kinds lists the journal's entries as kind, node and reason.
func kinds(j Journal) []string {
	var out []string
	for _, e := range j.Entries {
		out = append(out, e.Kind+" "+e.Node+" "+e.Reason)
	}
	return out
}

func TestJournalTellsWhatHappenedToAJobAndWhy(t *testing.T) {
	c, gh, _ := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: check, Priority: 5, Room: 0})
	b.poll(c, Offer{Class: check, Priority: 5, Room: 0})
	l := gh.listener(t, "check")
	l.Acquired([]Job{{Request: 7, Name: "lint", QueuedAt: t0}})
	b.poll(c, Offer{Class: check, Priority: 5, Room: 1, Start: 1})
	b.poll(c, Offer{Class: check, Priority: 5, Room: 1, Start: 1})
	if _, err := c.JIT(context.Background(), "b", RunnerRequest{Class: "check", Repo: check.Repo, Runner: "check-b-0001"}); err != nil {
		t.Fatal(err)
	}
	l.Started([]Job{{Request: 7, Runner: "check-b-0001"}})
	l.Ended([]Job{{Request: 7, Runner: "check-b-0001", Result: "succeeded"}})

	j := c.Journal(0)
	want := []string{
		"class-online  ",
		"job-seen  ",
		"job-waits  no node has room: a is full, b is full",
		"job-assigned b b starts it at once (priority 5); a is full",
		"job-started b ",
		"job-ended b ",
	}
	if got := kinds(j); !slices.Equal(got, want) {
		t.Fatalf("journal\n%q\nwant\n%q", got, want)
	}
	last := j.Entries[len(j.Entries)-1]
	if last.Job != "lint" || last.Result != "succeeded" || !last.QueuedAt.Equal(t0) || last.Class != "check" {
		t.Fatalf("the end lost the job's details: %+v", last)
	}
	if more := c.Journal(last.Seq); len(more.Entries) != 0 || more.Epoch != j.Epoch {
		t.Fatalf("after the last entry: %+v", more)
	}
}
