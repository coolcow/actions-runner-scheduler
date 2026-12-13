package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/coolcow/actions-runner-scheduler/internal/config"
)

func TestSleptForTellsStandbyFromSchedulingNoise(t *testing.T) {
	every := 5 * time.Second
	for _, c := range []struct {
		name       string
		mono, wall time.Duration
		want       time.Duration
	}{
		{"on time", every, every, 0},
		{"a busy machine fires late", every + 20*time.Second, every + 20*time.Second, 0},
		{"monotonic clock stopped during suspend", every, every + 3*time.Hour, 3 * time.Hour},
		{"paused VM: both clocks jumped", every + 3*time.Hour, every + 3*time.Hour, 3 * time.Hour},
		{"wall clock set back by NTP", every, every - time.Hour, 0},
	} {
		if got := sleptFor(c.mono, c.wall, every); got != c.want {
			t.Errorf("%s: sleptFor = %v, want %v", c.name, got, c.want)
		}
	}
}

type countScaler struct{ calls int }

func (c *countScaler) Scale(context.Context, *scaleset.RunnerScaleSetMessage) error {
	c.calls++
	return nil
}

func TestPollWatchNoticesAListenerThatStopsPolling(t *testing.T) {
	start := time.Now()
	inner := &countScaler{}
	w := newPollWatch(inner, start)
	if w.stalled(start.Add(pollStall-time.Second), pollStall) {
		t.Fatal("stalled before the limit")
	}
	if !w.stalled(start.Add(pollStall+time.Second), pollStall) {
		t.Fatal("a listener without a poll for longer than the limit is not stalled")
	}
	// An empty poll (nil message) counts as a poll too.
	if err := w.Scale(context.Background(), nil); err != nil || inner.calls != 1 {
		t.Fatalf("Scale: err %v, calls %d", err, inner.calls)
	}
	if w.stalled(time.Now().Add(pollStall-time.Second), pollStall) {
		t.Fatal("a poll did not reset the watch")
	}
	if pollStall <= scaleset.MessagePollTimeout {
		t.Fatalf("pollStall %v would end healthy long polls (%v)", pollStall, scaleset.MessagePollTimeout)
	}
}

func TestResumedEndsEverySessionAndOnlyThose(t *testing.T) {
	g := newGitHub(&config.Host{Name: "box"}, &signIn{token: "token"})
	ctx := context.Background()
	a, stopA := g.session(ctx, "a")
	b, stopB := g.session(ctx, "b")
	done, stopDone := g.session(ctx, "done")
	stopDone(nil) // a session that already ended is forgotten
	g.resumed(3*time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for name, c := range map[string]context.Context{"a": a, "b": b} {
		if !errors.Is(context.Cause(c), errResumed) {
			t.Errorf("session %s: cause %v, want errResumed", name, context.Cause(c))
		}
	}
	if errors.Is(context.Cause(done), errResumed) {
		t.Error("an ended session was ended again")
	}
	stopA(nil)
	stopB(nil)
	if len(g.sessions) != 0 {
		t.Errorf("sessions left: %v", g.sessions)
	}
}

func TestGitHubRequestsAreBounded(t *testing.T) {
	g := newGitHub(&config.Host{Name: "box"}, &signIn{token: "token"})
	if g.http == nil || g.http.Timeout == 0 {
		t.Fatal("requests to GitHub need a client with a timeout")
	}
	if requestBudget <= scaleset.MessagePollTimeout {
		t.Fatalf("requestBudget %v would cut off a healthy long poll", requestBudget)
	}
}
