package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
)

// A laptop that sleeps (standby, a WSL VM that Windows pauses) wakes up with TCP connections
// that look open but lead nowhere: the long poll of every listener and the reports to the
// overview wait on them until their timeouts run out, and Go's timers do not count the time
// the machine slept. So the scheduler watches for two things and reconnects at once:
//
//   - the machine slept: the wall clock moved much further than the monotonic one, or a
//     ticker fired much later than it should have (watchSleep);
//   - a listener went quiet: GitHub answers a long poll within about a minute, so a listener
//     that has not finished a poll for pollStall hangs, whatever the cause (pollWatch).

// errResumed and errStalled are the causes with which a listener's session is ended to start
// a new one.
var (
	errResumed = errors.New("the machine woke up from standby")
	errStalled = errors.New("no answer from GitHub's long poll")
)

const (
	// sleepCheck is how often watchSleep looks at the clocks.
	sleepCheck = 5 * time.Second
	// sleepGap is how much time may go missing between two checks before it counts as sleep.
	sleepGap = 30 * time.Second
	// pollStall is how long a listener may go without finishing a poll: two full poll
	// windows of the SDK and a minute for handling a message.
	pollStall = 2*scaleset.MessagePollTimeout + time.Minute
	// requestBudget bounds one request to GitHub, retries included, so a poll that retries on
	// a dead network ends with an error the listener logs instead of going silent.
	requestBudget = scaleset.MessagePollTimeout + time.Minute
)

// sleptFor says how long the machine slept between two checks every apart: mono is the time
// that passed by the monotonic clock, wall by the wall clock. Linux stops the monotonic clock
// during suspend, a paused VM may stop or jump either one; whichever lost more is what went
// missing. A gap of up to sleepGap is scheduling noise, not sleep.
func sleptFor(mono, wall, every time.Duration) time.Duration {
	missing := max(mono, wall) - every
	if missing <= sleepGap {
		return 0
	}
	return missing
}

// watchSleep calls resumed whenever the machine slept, until ctx ends.
func watchSleep(ctx context.Context, every time.Duration, resumed func(slept time.Duration)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	prev := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now := time.Now()
		// Round(0) drops the monotonic reading, so the difference is by the wall clock.
		if d := sleptFor(now.Sub(prev), now.Round(0).Sub(prev.Round(0)), every); d > 0 {
			resumed(d)
		}
		prev = now
	}
}

// pollWatch is a listener.Scaler that notes when the listener last finished a poll: the
// listener calls Scale once per poll, also when the poll brought no message.
type pollWatch struct {
	listener.Scaler
	last atomic.Int64 // unix nanoseconds
}

func newPollWatch(s listener.Scaler, now time.Time) *pollWatch {
	w := &pollWatch{Scaler: s}
	w.last.Store(now.UnixNano())
	return w
}

func (w *pollWatch) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	w.last.Store(time.Now().UnixNano())
	err := w.Scaler.Scale(ctx, msg)
	w.last.Store(time.Now().UnixNano())
	return err
}

// stalled reports whether the listener has not finished a poll for longer than limit.
func (w *pollWatch) stalled(now time.Time, limit time.Duration) bool {
	return now.Sub(time.Unix(0, w.last.Load())) > limit
}

// resumed ends every listener's session, so each starts a new one on a new connection at once,
// and drops the idle connections to GitHub that the sleep left behind.
func (g *github) resumed(slept time.Duration, log *slog.Logger) {
	log.Info("the machine was asleep; reconnecting to GitHub", "slept", slept.Round(time.Second).String())
	if g.http != nil {
		g.http.CloseIdleConnections()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, stop := range g.sessions {
		stop(errResumed)
	}
}
