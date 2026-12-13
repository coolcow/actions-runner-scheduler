package view

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Alert sends a message when a host falls silent (state "no report") and when it is back. The
// body is plain text with a Title header, which ntfy shows as a push notification and any other
// webhook receives as text.
type Alert struct {
	URL string `json:"url"`
	// TokenEnv names an environment variable with a Bearer token for the URL (optional).
	TokenEnv string `json:"tokenEnv"`
}

// Alerter watches the registry and sends alerts on status changes.
type Alerter struct {
	URL    string
	Token  string
	Client *http.Client
	Log    *slog.Logger
	last   map[string]string
}

// Run checks every interval until ctx ends. Hosts are only known after their first report, so
// a host that is already down when the overview starts raises no alert.
func (a *Alerter) Run(ctx context.Context, src Source, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		a.Check(ctx, src.Overview())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Check compares the overview with the last one and sends what changed.
func (a *Alerter) Check(ctx context.Context, o Overview) {
	if a.last == nil {
		a.last = map[string]string{}
	}
	seen := map[string]bool{}
	for _, h := range o.Hosts {
		seen[h.Name] = true
		prev, known := a.last[h.Name]
		a.last[h.Name] = h.Status
		switch {
		case h.Status == HostLost && known && prev != HostLost:
			a.send(ctx, h.Name+" stopped reporting",
				fmt.Sprintf("%s has sent no report since %s.", h.Name, h.LastSeen.Format("15:04 MST")), "high", "warning")
		case h.Status == HostOK && prev == HostLost:
			a.send(ctx, h.Name+" is back", h.Name+" reports again.", "default", "white_check_mark")
		}
	}
	for n := range a.last {
		if !seen[n] {
			delete(a.last, n)
		}
	}
}

func (a *Alerter) send(ctx context.Context, title, body, priority, tags string) {
	c := a.Client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.URL, strings.NewReader(body))
	if err == nil {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		req.Header.Set("Title", title)
		req.Header.Set("Priority", priority)
		req.Header.Set("Tags", tags)
		if a.Token != "" {
			req.Header.Set("Authorization", "Bearer "+a.Token)
		}
		var resp *http.Response
		if resp, err = c.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				err = fmt.Errorf("HTTP %d", resp.StatusCode)
			}
		}
	}
	if err != nil {
		a.Log.Warn("alert not sent", "title", title, "error", err)
		return
	}
	a.Log.Info("alert sent", "title", title)
}
