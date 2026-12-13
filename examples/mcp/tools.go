package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
)

// tool is one MCP tool: its definition as tools/list sends it, and what it does.
type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`

	// overrides: the tool needs an overview with an override file. write: it changes that file,
	// which takes a token with level write and an overview that can write. tools/list leaves
	// out what the caller cannot use; whether a call is allowed, only the API decides.
	overrides, write bool
	// updates: the tool asks for updates, which takes a token with level write and an overview
	// that offers updates ("updates" in its view.json).
	updates bool
	// run does the work for the caller c and returns the text the model reads.
	run func(ctx context.Context, s *server, c caller, arguments json.RawMessage) (string, error)
}

// allTools are the tools of this server, in the order tools/list sends them. Each one is a call
// of the REST API, with the answer turned into text a model reads well.
var allTools = []*tool{
	{
		Name:  "status",
		Title: "State of the runner hosts",
		Description: "Current state of the runner hosts: budget and use, every class with its running and waiting jobs " +
			"and the reason why jobs wait, every runner with its job and its CPU and memory use, and the overrides in force.",
		InputSchema: noArguments,
		Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": false},
		run:         status,
	},
	{
		Name:        "prio_list",
		Title:       "Priority overrides in force",
		Description: "List the time-limited priority overrides in force for the runners.",
		InputSchema: noArguments,
		Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": false},
		overrides:   true,
		run:         prioList,
	},
	{
		Name:  "prio_set",
		Title: "Set a priority override",
		Description: "Add a time-limited override, or replace the one with the same id. Select classes (runner class names), " +
			"repos (owner/repo) and/or hosts, and change them with priority (smaller starts first), exclusive and/or pause " +
			"(no new runners, to free a host or to hold a class back). The override ends after duration or at until, " +
			"at most 7 days ahead. Running jobs are never stopped.",
		InputSchema: map[string]any{
			"type":                 "object",
			"required":             []string{"id", "why"},
			"additionalProperties": false,
			"properties": map[string]any{
				"id":        property("string", "name of the override, like release: letters, digits, dots, dashes, underscores"),
				"classes":   list("runner classes to change, by name"),
				"repos":     list("every class of these repositories (owner/repo)"),
				"hosts":     list("only on these hosts; without classes or repos: every class there"),
				"priority":  map[string]any{"type": "integer", "minimum": 0, "description": "priority while the override is in force; smaller starts first"},
				"exclusive": property("boolean", "while the selected classes have jobs, no other class starts a runner"),
				"pause":     property("boolean", "start no new runner; running jobs finish, other hosts take new jobs"),
				"duration":  property("string", "how long it stays in force, like 90m or 3h; this or until"),
				"until":     property("string", "when it ends, RFC 3339 like 2026-11-09T15:00:00+01:00; this or duration"),
				"by":        property("string", "who sets it, a person or a session; default: the name of the API token"),
				"why":       property("string", "the reason, for everyone who sees the override"),
			},
		},
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": false},
		overrides:   true,
		write:       true,
		run:         prioSet,
	},
	{
		Name:        "prio_clear",
		Title:       "End a priority override",
		Description: "End a priority override now, before its time is up.",
		InputSchema: map[string]any{
			"type":                 "object",
			"required":             []string{"id"},
			"additionalProperties": false,
			"properties":           map[string]any{"id": property("string", "name of the override, as prio_list shows it")},
		},
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
		overrides:   true,
		write:       true,
		run:         prioClear,
	},
	{
		Name:  "versions",
		Title: "Versions and updates",
		Description: "What runs where: the build of the overview, the coordinator and every host, the newest version the " +
			"overview's updater found, and which parts are behind and could be updated.",
		InputSchema: noArguments,
		Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": false},
		run:         versionsTool,
	},
	{
		Name:  "update",
		Title: "Update the overview or hosts",
		Description: "Ask for an update. what=overview: the overview, the coordinator and the MCP server go together to the " +
			"newest version (all go back when one does not stay up). what=<host name>: that host goes to the overview's " +
			"version. what=all: the overview first if it is behind; otherwise every host that is behind. Running jobs are " +
			"never stopped. Look at versions before and after.",
		InputSchema: map[string]any{
			"type":                 "object",
			"required":             []string{"what"},
			"additionalProperties": false,
			"properties":           map[string]any{"what": property("string", "overview, all, or the name of a host")},
		},
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
		updates:     true,
		run:         updateTool,
	},
}

// noArguments is the schema of a tool that takes none.
var noArguments = map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}

func property(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func list(description string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": description}
}

// decode reads the arguments of a call into v and refuses what the tool does not know: an
// argument that is misspelled and silently dropped would change what an override does.
func decode(arguments json.RawMessage, v any) error {
	if len(arguments) == 0 || string(arguments) == "null" {
		arguments = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(arguments))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	var wrongType *json.UnmarshalTypeError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &wrongType) && wrongType.Field != "":
		return fmt.Errorf("argument %q has the wrong type: it is a %s", wrongType.Field, wrongType.Value)
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return fmt.Errorf("unknown argument %s", strings.TrimPrefix(err.Error(), "json: unknown field "))
	}
	return errors.New("the arguments must be a JSON object")
}

// status is GET /api/v1/hosts.
func status(ctx context.Context, s *server, c caller, _ json.RawMessage) (string, error) {
	l, err := s.api.hosts(ctx, c.token)
	if err != nil {
		return "", err
	}
	if len(l.Hosts) == 0 {
		return "no host has reported to the overview yet", nil
	}
	// The scheduler the overview was built with: a host on another one needs an update.
	current := ""
	if i, err := s.who(ctx, c.token); err == nil {
		current = i.SchedulerVersion
	}
	var b strings.Builder
	for _, h := range l.Hosts {
		writeHost(&b, h, l.Time, current)
	}
	return strings.TrimSpace(b.String()), nil
}

// writeHost describes one host. now is the clock of the overview, which all its times are
// compared with: the clock of this server may differ.
func writeHost(b *strings.Builder, h host, now time.Time, current string) {
	fmt.Fprintf(b, "host %s: ", h.Name)
	ago := span(now.Sub(h.LastSeen)) + " ago"
	switch h.Status {
	case "ok":
		b.WriteString("ok")
	case "lost":
		b.WriteString("LOST (silent although it should report; last report " + ago + ")")
	case "left":
		b.WriteString("left (its scheduler was stopped on purpose " + ago + ")")
	case "off":
		b.WriteString("off (a temporary host, idle and silent; last report " + ago + ")")
	default:
		b.WriteString(h.Status) // the API may add values
	}
	st := h.State
	if st == nil {
		b.WriteString("\n\n")
		return
	}
	fmt.Fprintf(b, ", %s, version %s", st.Lifetime, cmp.Or(st.Version, "unknown"))
	if mine := cmp.Or(st.SchedulerVersion, st.Version); current != "" && mine != current {
		b.WriteString(" (not the scheduler of the overview: needs an update)")
	}
	fmt.Fprintf(b, "; CPU %d of %d used, memory %d of %d MB", st.Used.CPU, st.Budget.CPU, st.Used.MemoryMB, st.Budget.MemoryMB)
	if len(st.Capacity.GPUs) > 0 {
		fmt.Fprintf(b, ", GPU %s", strings.Join(st.Capacity.GPUs, ","))
	}
	// A host with a schedule says when it changes next; one without always takes jobs.
	switch {
	case st.Until != nil && st.Accepting:
		fmt.Fprintf(b, ", takes new jobs until %s", stamp(*st.Until))
	case st.Until != nil:
		fmt.Fprintf(b, ", outside its schedule: no new jobs until %s", stamp(*st.Until))
	}
	b.WriteString("\n")
	for _, c := range st.Classes {
		writeClass(b, c, now)
	}
	// A host reports every override it has read, also one that is for another host: the target
	// is part of the line, and a class names the overrides that act on it.
	for _, o := range st.Overrides {
		fmt.Fprintf(b, "  override %s (%s for %s) until %s by %s: %s\n", o.ID, effect(o), target(o), stamp(o.Until), o.By, o.Why)
	}
	b.WriteString("\n")
}

func writeClass(b *strings.Builder, c class, now time.Time) {
	fmt.Fprintf(b, "  class %s", c.Name)
	if c.Repo != "" {
		fmt.Fprintf(b, " (%s)", c.Repo)
	}
	fmt.Fprintf(b, " priority %d", c.Priority)
	if len(c.Overrides) > 0 {
		fmt.Fprintf(b, " (under override %s)", strings.Join(c.Overrides, ", "))
	}
	fmt.Fprintf(b, ": %d running, %d waiting", c.Busy, c.Waiting)
	if c.Expected > 0 {
		fmt.Fprintf(b, " plus %d that GitHub took back to assign anew (their place is kept)", c.Expected)
	}
	if c.Paused {
		b.WriteString(", PAUSED by an override")
	}
	if c.Exclusive {
		b.WriteString(", exclusive")
	}
	if o := c.Offline; o != nil {
		fmt.Fprintf(b, ", NO CONNECTION TO GITHUB for %s", span(now.Sub(o.Since)))
		if o.Reason != "" {
			fmt.Fprintf(b, " (%s)", o.Reason)
		}
		b.WriteString(": no job arrives for this class")
	}
	if h := c.Hold; h != nil {
		b.WriteString(", waiting because ")
		switch h.Reason {
		case "budget":
			fmt.Fprintf(b, "the budget is full: the next runner needs %d CPU and %d MB, free are %d CPU and %d MB",
				h.Need.CPU, h.Need.MemoryMB, max(0, h.Free.CPU), max(0, h.Free.MemoryMB))
		case "reserved":
			fmt.Fprintf(b, "budget that frees up is reserved for the more urgent class %s", h.Blocker)
		case "exclusive":
			fmt.Fprintf(b, "class %s is exclusive", h.Blocker)
		case "max":
			b.WriteString("the class runs its maximum number of runners")
		case "paused":
			b.WriteString("an override pauses it here")
		case "backoff":
			fmt.Fprintf(b, "%d runner start(s) in a row failed", c.Failures)
			if c.RetryAt != nil {
				fmt.Fprintf(b, ", next try %s", stamp(*c.RetryAt))
			}
		default:
			b.WriteString(h.Reason) // the API may add reasons
		}
	}
	b.WriteString("\n")
	for _, r := range c.RunnerList {
		job := "idle"
		switch {
		case r.Job != nil:
			job = fmt.Sprintf("%s %q run %d", r.Job.Repo, r.Job.Name, r.Job.RunID)
		case r.Busy:
			job = "busy with a job from before the scheduler restarted"
		}
		fmt.Fprintf(b, "    runner %s: %s, for %s", r.Name, job, span(now.Sub(r.Started)))
		if u := r.Usage; u != nil {
			fmt.Fprintf(b, ", CPU %.1f of %g, memory %d of %d MB", u.CPUPercent/100, u.CPUs, u.MemoryMB, u.MemoryLimitMB)
			if u.Throttled {
				b.WriteString(" (AT ITS MEMORY LIMIT)")
			}
		}
		b.WriteString("\n")
	}
}

// prioList is GET /api/v1/overrides.
func prioList(ctx context.Context, s *server, c caller, _ json.RawMessage) (string, error) {
	l, err := s.api.overrides(ctx, c.token)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if len(l.Overrides) == 0 {
		b.WriteString("no overrides in force\n")
	} else {
		w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tFOR\tEFFECT\tUNTIL\tBY\tWHY")
		for _, o := range l.Overrides {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s (%s left)\t%s\t%s\n", o.ID, target(o), effect(o), stamp(o.Until), span(o.Until.Sub(l.Time)), o.By, o.Why)
		}
		w.Flush()
	}
	for _, bad := range l.Invalid {
		fmt.Fprintf(&b, "ignored entry of the override file: %s\n", bad)
	}
	return strings.TrimSpace(b.String()), nil
}

// prioSet is PUT /api/v1/overrides/{id}. Apart from the id its arguments are the body of that
// request as they are, so every rule about them is the API's and is checked there.
func prioSet(ctx context.Context, s *server, c caller, arguments json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
		overrideInput
	}
	if err := decode(arguments, &a); err != nil {
		return "", err
	}
	if a.ID == "" {
		return "", errors.New("id is required: the name of the override, like release")
	}
	o, replaced, err := s.api.setOverride(ctx, c.token, a.ID, a.overrideInput)
	if err != nil {
		return "", err
	}
	did := "added"
	if replaced {
		did = "replaced"
	}
	return fmt.Sprintf("%s override %s: %s for %s until %s, set by %s. The hosts apply it within a minute.",
		did, o.ID, effect(o), target(o), stamp(o.Until), o.By), nil
}

// prioClear is DELETE /api/v1/overrides/{id}.
func prioClear(ctx context.Context, s *server, c caller, arguments json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(arguments, &a); err != nil {
		return "", err
	}
	if a.ID == "" {
		return "", errors.New("id is required: the name of the override, as prio_list shows it")
	}
	if err := s.api.clearOverride(ctx, c.token, a.ID); err != nil {
		return "", err
	}
	return fmt.Sprintf("ended override %s. The hosts apply it within a minute.", a.ID), nil
}

// target says which classes an override selects.
func target(o override) string {
	t := strings.Join(append(append([]string(nil), o.Classes...), o.Repos...), ", ")
	if t == "" {
		t = "every class"
	}
	if len(o.Hosts) > 0 {
		t += " on " + strings.Join(o.Hosts, ", ")
	}
	return t
}

// effect says what an override changes.
func effect(o override) string {
	var e []string
	if o.Priority != nil {
		e = append(e, fmt.Sprintf("priority %d", *o.Priority))
	}
	if o.Exclusive {
		e = append(e, "exclusive")
	}
	if o.Pause {
		e = append(e, "paused")
	}
	return strings.Join(e, ", ")
}

// stamp is a time as the API writes it, in UTC.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// span is a duration for people, to the minute: "45m", "3h", "2h 30m", "1d 4h".
func span(d time.Duration) string {
	minutes := int(d.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		return "under a minute"
	}
	var parts []string
	if days := minutes / (24 * 60); days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours := minutes / 60 % 24; hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if m := minutes % 60; m > 0 && minutes < 24*60 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	return strings.Join(parts, " ")
}

// versionsTool is GET /api/v1/services and the hosts' versions from GET /api/v1/hosts.
func versionsTool(ctx context.Context, s *server, c caller, _ json.RawMessage) (string, error) {
	sv, err := s.api.services(ctx, c.token)
	if err != nil {
		return "", err
	}
	l, err := s.api.hosts(ctx, c.token)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "overview: %s\n", cmp.Or(sv.Overview.Version, "unknown"))
	if co := sv.Coordinator; co != nil {
		fmt.Fprintf(&b, "coordinator: %s", cmp.Or(co.Version, "unknown"))
		switch {
		case co.Reachable != nil && !*co.Reachable:
			b.WriteString(" (NOT REACHABLE from the overview)")
		case co.Differs:
			b.WriteString(" (differs from the overview)")
		}
		b.WriteString("\n")
	}
	if u := sv.Updater; u != nil {
		mode := "updates on request"
		if u.Auto {
			mode = "updates by itself"
		}
		fmt.Fprintf(&b, "updater: %s, follows %s, %s", u.Status, u.Follow, mode)
		switch {
		case u.Available != nil && u.Newer:
			fmt.Fprintf(&b, "; newer version %s is out (update what=overview)", u.Available.Version)
		case u.Available != nil:
			fmt.Fprintf(&b, "; newest version %s, nothing newer", u.Available.Version)
		case u.Problem != "":
			fmt.Fprintf(&b, "; found no version: %s", u.Problem)
		}
		writeUpdate(&b, u.Update)
		if u.UpdateRequested {
			b.WriteString("; an update was asked for and waits for the updater")
		}
		b.WriteString("\n")
		for _, x := range u.Services {
			fmt.Fprintf(&b, "  service %s: %s\n", x.Name, cmp.Or(x.Version, "unknown"))
		}
	} else {
		b.WriteString("updater: none reports to the overview, so the overview is updated by hand on its machine\n")
	}
	for _, h := range l.Hosts {
		fmt.Fprintf(&b, "host %s (%s): ", h.Name, h.Status)
		if h.State == nil {
			b.WriteString("no report\n")
			continue
		}
		b.WriteString(cmp.Or(h.State.Version, "unknown"))
		switch u := h.State.Update; {
		case u == nil:
			b.WriteString(", does not update from the overview")
		case behind(h):
			fmt.Fprintf(&b, ", behind the overview (update what=%s)", h.Name)
		default:
			b.WriteString(", up to date")
		}
		if u := h.State.Update; u != nil {
			writeUpdate(&b, *u)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()), nil
}

// writeUpdate adds how the last update went.
func writeUpdate(b *strings.Builder, u updateStatus) {
	switch u.State {
	case "running":
		fmt.Fprintf(b, "; UPDATING to %s now", u.Target)
	case "failed":
		fmt.Fprintf(b, "; LAST UPDATE to %s FAILED: %s", u.Target, u.Message)
	}
}

// behind says whether a host that updates from the overview could go forward.
func behind(h host) bool {
	u := h.State.Update
	return u != nil && u.Compared != nil && u.Compared.Newer
}

func updateTool(ctx context.Context, s *server, c caller, arguments json.RawMessage) (string, error) {
	var in struct {
		What string `json:"what"`
	}
	if err := decode(arguments, &in); err != nil {
		return "", err
	}
	switch in.What {
	case "":
		return "", errors.New("what is required: overview, all, or the name of a host")
	case "overview":
		target, err := s.api.updateServices(ctx, c.token)
		if err != nil {
			return "", err
		}
		return "the updater takes the request within half a minute and updates the overview, the coordinator and the MCP server" +
			to(target) + "; hosts follow only when asked (update what=all afterwards)", nil
	case "all":
		sv, err := s.api.services(ctx, c.token)
		if err != nil {
			return "", err
		}
		if u := sv.Updater; u != nil && u.Newer {
			target, err := s.api.updateServices(ctx, c.token)
			if err != nil {
				return "", err
			}
			return "the overview goes first" + to(target) + ": once versions shows it on the new version, call update what=all " +
				"again to bring the hosts to it", nil
		}
		l, err := s.api.hosts(ctx, c.token)
		if err != nil {
			return "", err
		}
		var asked, failed []string
		for _, h := range l.Hosts {
			if h.State == nil || !behind(h) || h.Status != "ok" {
				continue
			}
			if _, err := s.api.updateHost(ctx, c.token, h.Name); err != nil {
				failed = append(failed, h.Name+" ("+err.Error()+")")
				continue
			}
			asked = append(asked, h.Name)
		}
		var b strings.Builder
		if len(asked) == 0 && len(failed) == 0 {
			return "the overview is current and no host that reports is behind it: nothing to update", nil
		}
		if len(asked) > 0 {
			fmt.Fprintf(&b, "asked %s to update to the overview's version %s", strings.Join(asked, ", "), sv.Overview.Version)
		}
		if len(failed) > 0 {
			if b.Len() > 0 {
				b.WriteString("; ")
			}
			fmt.Fprintf(&b, "not asked: %s", strings.Join(failed, ", "))
		}
		return b.String(), nil
	}
	target, err := s.api.updateHost(ctx, c.token, in.What)
	if err != nil {
		return "", err
	}
	return "host " + in.What + " takes the request with its next report and updates" + to(target), nil
}

func to(target string) string {
	if target == "" {
		return ""
	}
	return " to " + target
}
