package view

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/plan"
)

// Alert sends a message when something needs a person: a node falls silent, jobs wait long, a
// class does not reach GitHub, runners fail to start, a job runs out of memory. Each problem
// gives one message when it starts and one when it is over. The body is plain text with Title,
// Priority and Tags headers, which ntfy shows as a push notification and any other webhook
// receives as text.
type Alert struct {
	URL string `json:"url"`
	// TokenEnv names an environment variable with a Bearer token for the URL (optional).
	TokenEnv string `json:"tokenEnv"`
	// WaitMinutes: jobs of a class that wait longer raise an alert (default 30).
	WaitMinutes int `json:"waitMinutes,omitempty"`
	// OfflineMinutes: a class that does not reach GitHub for longer raises one (default 10).
	OfflineMinutes int `json:"offlineMinutes,omitempty"`
	// StartFailures: this many failed runner starts in a row raise one (default 3).
	StartFailures int `json:"startFailures,omitempty"`
	// Mute switches kinds of alerts off: AlertNode, AlertWait, AlertOffline, AlertStart, AlertOOM.
	Mute []string `json:"mute,omitempty"`
}

// Kinds of alerts, as Alert.Mute names them.
const (
	AlertNode    = "node"
	AlertWait    = "wait"
	AlertOffline = "offline"
	AlertStart   = "start"
	AlertOOM     = "oom"
)

// Limits against a flood of messages.
const (
	// oomQuiet: after an out-of-memory message for a class on a node, the next waits this
	// long and counts what came in between.
	oomQuiet = 15 * time.Minute
	// alertsPerMinute bounds the messages of all kinds; what is over is folded into one.
	alertsPerMinute = 10
)

func (a Alert) check() error {
	if a.WaitMinutes < 0 || a.OfflineMinutes < 0 || a.StartFailures < 0 {
		return errors.New("view config: alert.waitMinutes, offlineMinutes and startFailures must not be negative")
	}
	for _, k := range a.Mute {
		if !slices.Contains([]string{AlertNode, AlertWait, AlertOffline, AlertStart, AlertOOM}, k) {
			return fmt.Errorf("view config: alert.mute: unknown kind %q (node, wait, offline, start, oom)", k)
		}
	}
	return nil
}

func (a Alert) wait() time.Duration {
	return time.Duration(orDefault(a.WaitMinutes, 30)) * time.Minute
}

func (a Alert) offline() time.Duration {
	return time.Duration(orDefault(a.OfflineMinutes, 10)) * time.Minute
}

func (a Alert) failures() int { return orDefault(a.StartFailures, 3) }

func (a Alert) muted(kind string) bool { return slices.Contains(a.Mute, kind) }

func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// Alerter watches the registry and sends alerts on status changes.
type Alerter struct {
	URL    string
	Token  string
	Rules  Alert
	Client *http.Client
	Log    *slog.Logger

	last map[string]string // host → status at the last check
	// open holds the problems told about and not yet over, by kind, host and class.
	open map[string]bool
	// seen is the time of the newest event of each host already looked at.
	seen map[string]time.Time
	// oom keeps, per host and class, when the last out-of-memory message went out and how
	// many kills came since.
	oom map[string]*oomState
	// sent are the times of the messages of the last minute; queue what waits for room.
	sent  []time.Time
	queue []message
}

type oomState struct {
	last    time.Time
	pending int
	job     *manager.Job
}

type message struct {
	title, body, priority, tags string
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
		a.last, a.open, a.seen, a.oom = map[string]string{}, map[string]bool{}, map[string]time.Time{}, map[string]*oomState{}
	}
	now := o.Time
	if now.IsZero() {
		now = time.Now()
	}
	hosts := map[string]bool{}
	for _, h := range o.Hosts {
		hosts[h.Name] = true
		a.host(h)
		if h.Status == HostOK && h.State != nil {
			a.classes(h, now)
			a.events(h, now)
		}
	}
	for n := range a.last {
		if !hosts[n] {
			delete(a.last, n)
			delete(a.seen, n)
		}
	}
	for k := range a.open {
		if !hosts[hostOfKey(k)] {
			delete(a.open, k)
		}
	}
	for k, s := range a.oom {
		switch {
		case !hosts[hostOfKey(k)]:
			delete(a.oom, k)
		case s.pending > 0 && now.Sub(s.last) >= oomQuiet:
			host, class := splitKey(k)
			a.add(oomMessage(host, class, s.pending, s.job, true))
			s.last, s.pending, s.job = now, 0, nil
		}
	}
	a.flush(ctx, now)
}

func (a *Alerter) host(h Host) {
	prev, known := a.last[h.Name]
	a.last[h.Name] = h.Status
	if a.Rules.muted(AlertNode) {
		return
	}
	switch {
	case h.Status == HostLost && known && prev != HostLost:
		a.add(message{h.Name + " stopped reporting",
			fmt.Sprintf("%s has sent no report since %s.", h.Name, h.LastSeen.Format("15:04 MST")), "high", "warning"})
	case h.Status == HostOK && prev == HostLost:
		a.add(message{h.Name + " is back", h.Name + " reports again.", "default", "white_check_mark"})
	}
}

// classes raises and ends the problems of each class of a host that reports.
func (a *Alerter) classes(h Host, now time.Time) {
	present := map[string]bool{}
	for _, c := range h.State.Classes {
		where := c.Name + " on " + h.Name
		if !a.Rules.muted(AlertWait) {
			key := alertKey(AlertWait, h.Name, c.Name)
			present[key] = true
			long := c.WaitingSince != nil && now.Sub(*c.WaitingSince) >= a.Rules.wait()
			a.toggle(key, long, func() message {
				body := fmt.Sprintf("The oldest job of %s has waited %s.", where, minutes(now.Sub(*c.WaitingSince)))
				if c.Hold != nil {
					body += " Reason: " + holdText(c.Hold) + "."
				}
				return message{"Jobs of " + where + " wait long", body, "default", "hourglass"}
			}, func() message {
				return message{"Jobs of " + where + " move again", "No job of " + where + " waits long any more.", "low", "white_check_mark"}
			})
		}
		if !a.Rules.muted(AlertOffline) {
			key := alertKey(AlertOffline, h.Name, c.Name)
			present[key] = true
			off := c.Offline != nil && now.Sub(c.Offline.Since) >= a.Rules.offline()
			a.toggle(key, off, func() message {
				body := fmt.Sprintf("No job arrives for %s: it has not reached GitHub for %s.", where, minutes(now.Sub(c.Offline.Since)))
				if c.Offline.Reason != "" {
					body += " " + c.Offline.Reason + "."
				}
				return message{where + " does not reach GitHub", body, "high", "electric_plug"}
			}, func() message {
				return message{where + " reaches GitHub again", where + " takes jobs again.", "default", "white_check_mark"}
			})
		}
		if !a.Rules.muted(AlertStart) {
			key := alertKey(AlertStart, h.Name, c.Name)
			present[key] = true
			// Ended only once a runner started (the count is back at 0), not when it merely dips.
			failing := c.Failures >= a.Rules.failures() || (a.open[key] && c.Failures > 0)
			a.toggle(key, failing, func() message {
				return message{"Runners of " + where + " fail to start",
					fmt.Sprintf("%d runner starts of %s failed in a row. The node's log says why (image, Docker, memory).", c.Failures, where), "high", "x"}
			}, func() message {
				return message{"Runners of " + where + " start again", "A runner of " + where + " started.", "low", "white_check_mark"}
			})
		}
	}
	// A class that left the node takes its problems with it, without a message.
	for k := range a.open {
		if hostOfKey(k) == h.Name && !present[k] {
			delete(a.open, k)
		}
	}
}

// toggle sends start when a problem begins and end when it is over.
func (a *Alerter) toggle(key string, on bool, start, end func() message) {
	switch {
	case on && !a.open[key]:
		a.open[key] = true
		a.add(start())
	case !on && a.open[key]:
		delete(a.open, key)
		a.add(end())
	}
}

// events tells about out-of-memory kills in the decision log of a host. Events from before the
// host was first seen are not news: they came with its first report.
func (a *Alerter) events(h Host, now time.Time) {
	newest, known := a.seen[h.Name]
	latest := newest
	for _, e := range h.State.Events {
		if e.Time.After(latest) {
			latest = e.Time
		}
		if !known || !e.Time.After(newest) || e.Kind != manager.EventOOM || a.Rules.muted(AlertOOM) {
			continue
		}
		key := alertKey(AlertOOM, h.Name, e.Class)
		s := a.oom[key]
		if s == nil {
			s = &oomState{}
			a.oom[key] = s
		}
		n := max(e.Count, 1)
		if !s.last.IsZero() && now.Sub(s.last) < oomQuiet {
			s.pending += n
			s.job = cmpJob(e.Job, s.job)
			continue
		}
		a.add(oomMessage(h.Name, e.Class, n, e.Job, false))
		s.last = now
	}
	a.seen[h.Name] = latest
}

func cmpJob(j, prev *manager.Job) *manager.Job {
	if j != nil {
		return j
	}
	return prev
}

func oomMessage(host, class string, n int, job *manager.Job, later bool) message {
	where := class + " on " + host
	what := "A job of " + where + " ran out of memory"
	if later {
		what = fmt.Sprintf("More jobs of %s ran out of memory", where)
	}
	body := fmt.Sprintf("The kernel killed %d process%s in a runner of %s", n, plural(n, "es"), where)
	if later {
		body += " in the last minutes"
	}
	if job != nil && job.Name != "" {
		body += fmt.Sprintf(", last in job %q of %s", job.Name, job.Repo)
	}
	body += ". Give the class more memory, or the job less to do at once."
	return message{what, body, "high", "boom"}
}

// add queues a message for flush.
func (a *Alerter) add(m message) { a.queue = append(a.queue, m) }

// flush sends what is queued, at most alertsPerMinute a minute. When more wait than there is
// room for, the rest goes out as one message that lists their titles.
func (a *Alerter) flush(ctx context.Context, now time.Time) {
	a.sent = slices.DeleteFunc(a.sent, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	room := alertsPerMinute - len(a.sent)
	if room <= 0 || len(a.queue) == 0 {
		return
	}
	if len(a.queue) > room {
		rest := a.queue[room-1:]
		titles := make([]string, len(rest))
		for i, m := range rest {
			titles[i] = m.title
		}
		a.queue = append(a.queue[:room-1:room-1], message{fmt.Sprintf("%d more alerts", len(rest)),
			strings.Join(titles, "\n"), "high", "warning"})
	}
	for _, m := range a.queue {
		a.send(ctx, m)
		a.sent = append(a.sent, now)
	}
	a.queue = nil
}

func (a *Alerter) send(ctx context.Context, m message) {
	c := a.Client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.URL, strings.NewReader(m.body))
	if err == nil {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		req.Header.Set("Title", m.title)
		req.Header.Set("Priority", m.priority)
		req.Header.Set("Tags", m.tags)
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
		a.Log.Warn("alert not sent", "title", m.title, "error", err)
		return
	}
	a.Log.Info("alert sent", "title", m.title)
}

func alertKey(kind, host, class string) string { return host + "\x00" + class + "\x00" + kind }

func hostOfKey(k string) string {
	h, _, _ := strings.Cut(k, "\x00")
	return h
}

func splitKey(k string) (host, class string) {
	host, rest, _ := strings.Cut(k, "\x00")
	class, _, _ = strings.Cut(rest, "\x00")
	return host, class
}

func minutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m >= 120 {
		return fmt.Sprintf("%d hours", m/60)
	}
	return fmt.Sprintf("%d minute%s", m, plural(m, "s"))
}

func plural(n int, s string) string {
	if n == 1 {
		return ""
	}
	return s
}

// holdText says in words why waiting jobs get no runner, like the page does.
func holdText(h *plan.Hold) string {
	switch h.Reason {
	case plan.ReasonBudget:
		return "the node's budget is full"
	case plan.ReasonReserved:
		return "room is kept for " + h.Blocker
	case plan.ReasonMax:
		return "the class runs as many runners as it may"
	case plan.ReasonExclusive:
		return h.Blocker + " runs alone"
	case plan.ReasonPaused:
		return "the class is paused"
	case manager.ReasonBackoff:
		return "runners failed to start, the class backs off"
	}
	return h.Reason
}
