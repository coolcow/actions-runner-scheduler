package view

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/dispatch"
	"github.com/coolcow/actions-runner-scheduler/internal/manager"
)

// Journal makes up the coordinator's journal from the demo's jobs: where each went and why,
// and why the waiting ones wait.
func (d *Demo) Journal(after int64) dispatch.Journal {
	o := d.Overview()
	var nodes []string
	for _, h := range o.Hosts {
		if h.State != nil && h.Status == HostOK {
			nodes = append(nodes, h.Name)
		}
	}
	others := func(not string, why string) string {
		var out []string
		for _, n := range nodes {
			if n != not {
				out = append(out, n+" "+why)
			}
		}
		if len(out) == 0 {
			return ""
		}
		return "; " + strings.Join(out, ", ")
	}
	var es []dispatch.Entry
	req := int64(9000)
	add := func(host string, c *manager.ClassStatus, j *manager.Job, start time.Time, end *time.Time, result string, i int) {
		req++
		repo := "https://github.com/" + j.Repo
		base := dispatch.Entry{Class: c.Name, Repo: repo, Request: req, Job: j.Name, RunID: j.RunID}
		wait := time.Duration(20+(i*37)%90) * time.Second
		if i%5 == 2 {
			wait += time.Duration(2+i%4) * time.Minute
		}
		queued := start.Add(-wait)
		base.QueuedAt = queued
		e := base
		e.Time, e.Kind = queued, dispatch.EntrySeen
		es = append(es, e)
		if wait > time.Minute {
			e = base
			e.Time, e.Kind, e.Reason = queued.Add(time.Second), dispatch.EntryWaits, "no node has room: "+strings.Join(full(nodes), ", ")
			es = append(es, e)
		}
		e = base
		e.Time, e.Kind, e.Node = start.Add(-15*time.Second), dispatch.EntryAssigned, host
		e.Reason = fmt.Sprintf("%s starts it at once (priority %d)%s", host, c.Priority, others(host, "is full"))
		es = append(es, e)
		e = base
		e.Time, e.Kind, e.Node, e.Runner = start, dispatch.EntryStarted, host, c.Name+"-"+host
		es = append(es, e)
		if end != nil {
			e = base
			e.Time, e.Kind, e.Node, e.Result = *end, dispatch.EntryEnded, host, result
			es = append(es, e)
		}
	}
	i := 0
	for _, h := range o.Hosts {
		if h.State == nil {
			continue
		}
		classes := map[string]*manager.ClassStatus{}
		for k := range h.State.Classes {
			c := &h.State.Classes[k]
			if !c.Coordinated {
				continue
			}
			classes[c.Name] = c
			for _, r := range c.RunnerList {
				if r.Job != nil && r.BusySince != nil {
					i++
					add(h.Name, c, r.Job, *r.BusySince, nil, "", i)
				}
			}
			for w := range c.Waiting {
				req++
				queued := o.Time.Add(-time.Duration(1+w*3) * time.Minute)
				base := dispatch.Entry{Class: c.Name, Repo: "https://github.com/" + c.Repo, Request: req, Job: "test / part " + fmt.Sprint(w+1), QueuedAt: queued}
				e := base
				e.Time, e.Kind = queued, dispatch.EntrySeen
				es = append(es, e)
				e = base
				e.Time, e.Kind, e.Node = queued.Add(20*time.Second), dispatch.EntryAssigned, h.Name
				e.Reason = fmt.Sprintf("%s has room to queue it (priority %d)%s", h.Name, c.Priority, others(h.Name, "is full"))
				es = append(es, e)
			}
		}
		start := map[string]manager.Event{}
		for _, ev := range h.State.Events {
			c := classes[ev.Class]
			if c == nil || ev.Job == nil {
				continue
			}
			switch ev.Kind {
			case manager.EventJobStart:
				start[ev.Runner] = ev
			case manager.EventJobFinish:
				if s, ok := start[ev.Runner]; ok {
					i++
					t := ev.Time
					add(h.Name, c, s.Job, s.Time, &t, ev.Result, i)
				}
			}
		}
	}
	slices.SortStableFunc(es, func(a, b dispatch.Entry) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.Request, b.Request))
	})
	var out []dispatch.Entry
	for k := range es {
		es[k].Seq = int64(k + 1)
		if es[k].Seq > after && !es[k].Time.After(o.Time) {
			out = append(out, es[k])
		}
	}
	// The made-up entries change with the clock: a new epoch every minute makes the page read them anew.
	return dispatch.Journal{Epoch: fmt.Sprintf("demo-%d", o.Time.Unix()/60), Entries: out}
}

func full(nodes []string) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n + " is full"
	}
	return out
}
