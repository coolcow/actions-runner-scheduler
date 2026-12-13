package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/update"
)

// Reporter sends the manager's state to the overview page, so hosts register themselves there.
type Reporter struct {
	URL      string
	Token    string
	Interval time.Duration
	Client   *http.Client
	Log      *slog.Logger
	// Updater, when set, reports the state of updates and acts on the overview's answers.
	Updater *update.Updater
}

// Run reports until ctx ends. Failures are logged once until the next success, so an overview
// that is down does not flood the log; the manager keeps working without it.
func (r *Reporter) Run(ctx context.Context, m *Manager) {
	if r.Client == nil {
		r.Client = &http.Client{Timeout: 5 * time.Second}
	}
	tick := time.NewTicker(r.Interval)
	defer tick.Stop()
	failing := false
	changed := m.Changed()
	for {
		sent := time.Now()
		order, err := r.Send(ctx, r.state(m))
		if err == nil && order != nil && r.Updater != nil {
			r.Updater.Handle(ctx, *order)
		}
		if err != nil {
			// The connection may be one that a standby or a network change left dead: the next
			// report dials a new one instead of waiting on it again.
			r.Client.CloseIdleConnections()
		}
		switch {
		case err != nil && !failing:
			r.Log.Warn("report to overview failed", "url", r.URL, "error", err)
			failing = true
		case err == nil && failing:
			r.Log.Info("report to overview works again", "url", r.URL)
			failing = false
		}
		select {
		case <-ctx.Done():
			r.signOff(ctx, m)
			return
		case <-tick.C:
		case <-changed:
			// A job started or ended: tell the overview now, but not more often than
			// reportGap, and the next tick comes a full interval later.
			if wait := reportGap - time.Since(sent); wait > 0 {
				select {
				case <-ctx.Done():
					r.signOff(ctx, m)
					return
				case <-time.After(wait):
				}
			}
			tick.Reset(r.Interval)
		}
	}
}

// signOff tells the overview that this host leaves, so it shows "signed off" at once instead
// of "lost" later.
func (r *Reporter) signOff(ctx context.Context, m *Manager) {
	st := r.state(m)
	st.Leaving = true
	bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := r.Send(bye, st); err != nil {
		r.Log.Warn("sign-off at the overview failed", "error", err)
	}
}

// reportGap is the least time between two reports when the decision log changes faster.
const reportGap = 2 * time.Second

func (r *Reporter) state(m *Manager) State {
	st := m.State()
	if r.Updater != nil {
		u := r.Updater.Status()
		st.Update = &u
	}
	return st
}

// Send posts one state and returns the overview's answer: what version it runs and whether
// someone asked this host to update (nil from an overview that does not say).
func (r *Reporter) Send(ctx context.Context, st State) (*update.Order, error) {
	body, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.Token)
	c := r.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil
	}
	var o update.Order
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&o); err != nil || o.Version == "" {
		return nil, nil
	}
	return &o, nil
}
