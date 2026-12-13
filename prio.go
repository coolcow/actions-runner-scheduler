package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/override"
)

const prioUsage = `actions-runner-scheduler prio [-repo owner/repo] [-branch priority] [-path priority.json] <command>

  list                          show the overrides in force
  set -id ID (-classes a,b | -repos owner/repo | -hosts h1,h2) (-priority N | -exclusive | -pause)
      (-for 3h | -until 2026-11-09T15:00:00+01:00) -by WHO -why TEXT
                                add or replace an override (at most 7 days)
  clear -id ID                  end an override now

The repository comes from -repo or RUNNER_SCHEDULER_PRIORITY_REPO, the token from GITHUB_TOKEN (or GH_TOKEN);
it needs Contents: Read and write on that repository.
`

// runPrio is the prio command (docs/overrides.md).
func runPrio(ctx context.Context, args []string, out io.Writer, src *override.Source, now time.Time) error {
	fs := flag.NewFlagSet("prio", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, prioUsage) }
	repo := fs.String("repo", os.Getenv("RUNNER_SCHEDULER_PRIORITY_REPO"), "repository with the override file (owner/repo)")
	branch := fs.String("branch", "priority", "branch of the override file")
	path := fs.String("path", "priority.json", "path of the override file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return errors.New("prio: command missing")
	}
	if *repo == "" {
		return errors.New("prio: -repo or RUNNER_SCHEDULER_PRIORITY_REPO is required")
	}
	src.Repo, src.Branch, src.Path = *repo, *branch, *path

	cmd, rest := fs.Arg(0), fs.Args()[1:]
	raw, sha, err := src.Get(ctx)
	if err != nil {
		return err
	}
	f, err := override.Parse(raw)
	if err != nil {
		return err
	}
	for _, bad := range f.Invalid {
		fmt.Fprintln(out, "ignored invalid entry", bad)
	}
	switch cmd {
	case "list":
		printOverrides(out, f.Active(now), now)
		return nil
	case "set":
		o, err := parseSet(rest, now)
		if err != nil {
			return err
		}
		if err := src.Put(ctx, f.Set(o, now).Marshal(), sha, fmt.Sprintf("prio: set %s until %s\n\n%s (%s)",
			o.ID, o.Until.Format(time.RFC3339), o.Why, o.By)); err != nil {
			return err
		}
		fmt.Fprintf(out, "set %s until %s; the managers apply it within a minute\n", o.ID, o.Until.Local().Format("02.01. 15:04"))
		return nil
	case "clear":
		cs := flag.NewFlagSet("clear", flag.ContinueOnError)
		cs.SetOutput(out)
		id := cs.String("id", "", "override to end")
		if err := cs.Parse(rest); err != nil {
			return err
		}
		nf, found := f.Clear(*id, now)
		if !found {
			return fmt.Errorf("prio: no override %q in force", *id)
		}
		if err := src.Put(ctx, nf.Marshal(), sha, "prio: clear "+*id); err != nil {
			return err
		}
		fmt.Fprintf(out, "cleared %s\n", *id)
		return nil
	}
	fs.Usage()
	return fmt.Errorf("prio: unknown command %q", cmd)
}

func parseSet(args []string, now time.Time) (override.Override, error) {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	id := fs.String("id", "", "name of the override, e.g. release")
	classes := fs.String("classes", "", "class names, comma-separated")
	repos := fs.String("repos", "", "repositories (owner/repo), comma-separated")
	prio := fs.Int("priority", -1, "priority in force (smaller starts first)")
	excl := fs.Bool("exclusive", false, "while the classes have demand, no other class starts")
	hosts := fs.String("hosts", "", "only on these hosts (names from host.json), comma-separated; alone: every class there")
	pause := fs.Bool("pause", false, "start no new runner; running jobs finish, other hosts take new ones")
	dur := fs.Duration("for", 0, "how long, e.g. 3h")
	until := fs.String("until", "", "end time (RFC 3339)")
	by := fs.String("by", "", "who sets it (person or session)")
	why := fs.String("why", "", "why")
	if err := fs.Parse(args); err != nil {
		return override.Override{}, fmt.Errorf("prio set: %w", err)
	}
	o := override.Override{ID: *id, Classes: split(*classes), Repos: split(*repos), Hosts: split(*hosts), Exclusive: *excl, Pause: *pause, By: *by, Why: *why}
	if *prio >= 0 {
		o.Priority = prio
	}
	switch {
	case *dur > 0 && *until != "":
		return o, errors.New("prio set: -for or -until, not both")
	case *dur > 0:
		o.Until = now.Add(*dur).Truncate(time.Second)
	case *until != "":
		t, err := time.Parse(time.RFC3339, *until)
		if err != nil {
			return o, fmt.Errorf("prio set: -until: %w", err)
		}
		o.Until = t
	}
	if !o.Until.After(now) && !o.Until.IsZero() {
		return o, errors.New("prio set: the end is in the past")
	}
	if err := o.Validate(now); err != nil {
		return o, fmt.Errorf("prio set: %w", err)
	}
	return o, nil
}

func split(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func printOverrides(out io.Writer, active []override.Override, now time.Time) {
	if len(active) == 0 {
		fmt.Fprintln(out, "no overrides in force")
		return
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tFOR\tEFFECT\tUNTIL\tBY\tWHY")
	for _, o := range active {
		var effect []string
		if o.Priority != nil {
			effect = append(effect, fmt.Sprintf("priority %d", *o.Priority))
		}
		if o.Exclusive {
			effect = append(effect, "exclusive")
		}
		if o.Pause {
			effect = append(effect, "paused")
		}
		target := strings.Join(append(append([]string(nil), o.Classes...), o.Repos...), ",")
		if target == "" {
			target = "all"
		}
		if len(o.Hosts) > 0 {
			target += " on " + strings.Join(o.Hosts, ",")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s (%s)\t%s\t%s\n", o.ID, target,
			strings.Join(effect, ", "), o.Until.Local().Format("02.01. 15:04"), o.Until.Sub(now).Round(time.Minute), o.By, o.Why)
	}
	w.Flush()
}

func prioToken() string {
	if t := os.Getenv("GITHUB_TOKEN"); t != "" {
		return t
	}
	return os.Getenv("GH_TOKEN")
}
