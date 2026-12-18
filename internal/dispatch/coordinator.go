package dispatch

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// GitHub is the coordinator's side of GitHub: one scale set per class, with the session of its
// listener (the main package implements it with github.com/actions/scaleset).
type GitHub interface {
	// Listen keeps the class's scale set and its session until ctx ends, tells l what arrives and
	// acquires every job GitHub offers. It returns only when ctx ends.
	Listen(ctx context.Context, c Class, l Listener)
	// JIT registers a runner in the class's scale set and returns its one-time configuration.
	JIT(ctx context.Context, c Class, runner string) (string, error)
	// Release takes a runner's registration back; busy: GitHub refused, the runner has a job.
	Release(ctx context.Context, c Class, runner string) (busy bool, err error)
}

// Listener is what the session of one class tells the coordinator.
type Listener interface {
	// Capacity is how many jobs the class's scale set takes now: those it has, the room of the
	// machines, and the jobs GitHub holds for it, so that none waits unseen at GitHub.
	Capacity() int
	Connected()
	Disconnected(reason string)
	// Acquired are jobs the coordinator now holds; Started and Ended are jobs that started or
	// ended (Ended without a runner: it left before it had one).
	Acquired(jobs []Job)
	Started(jobs []Job)
	Ended(jobs []Job)
	Statistics(st Stats)
}

// Stats is what GitHub's statistics of a scale set say.
type Stats struct {
	// Available is the number of jobs GitHub holds for the scale set without offering them.
	Available int
	// Waiting is the number of jobs assigned to the scale set without a runner.
	Waiting int
	// Initial: the statistics a new session starts with. Waiting jobs the coordinator does not
	// know (assigned to an earlier session, or never offered) it hands out as jobs without
	// details, at any time; the first runner that takes one names it.
	Initial bool
}

const (
	// classUnoffered is how long the listener of a class runs on after no machine offers it.
	classUnoffered = time.Minute
	// machineGone is how long a machine may stay silent before its waiting jobs go to others.
	machineGone = PollWait + 40*time.Second
	// jobForget drops a job of which nothing was heard for that long.
	jobForget = 48 * time.Hour
	// maxNews bounds the news kept for a machine that does not fetch them; when it is reached, the
	// machine starts over (as after its restart).
	maxNews = 1000
)

// Coordinator hands the jobs of the coordinated classes to the machines. It is safe for concurrent
// use.
type Coordinator struct {
	gh  GitHub
	log *slog.Logger
	ctx context.Context
	now func() time.Time

	mu       sync.Mutex
	classes  map[string]*class
	machines map[string]*machine
	// unknownID numbers the jobs without details downwards from -1.
	unknownID int64
	// epoch names this run of the coordinator (Answer.Epoch).
	epoch string
	// journal is what the coordinator did, and why (Journal); seq numbers its entries.
	journal []Entry
	seq     int64
	// Allowed, when set, names the classes (Class.Key) a machine may offer, and whether it knows
	// them at all: a machine whose configuration the coordinator keeps offers only its
	// classes there, so a stolen report token cannot claim the jobs of other repositories. Set
	// it before the first poll.
	Allowed func(host string) (keys map[string]bool, known bool)
	// Versions, when set, gives the versions of a machine's configuration and of the overrides
	// that each answer carries (Answer.Versions); call Wake when one changes.
	Versions func(host string) Versions
}

type class struct {
	spec Class
	jobs map[int64]*job
	// available is what GitHub holds without offering it (its statistics).
	available int
	// offline is why the session is down, "" while it runs.
	offline string
	// ended holds the runners whose job ended a moment ago: a machine may still report them
	// busy, and they no longer count.
	ended map[string]time.Time
	// told is the capacity last told to GitHub (-1 before the first), logged when it changes.
	told int
	// stop ends the class's listener; nil while none runs.
	stop context.CancelFunc
	// unoffered is since when no machine offers the class (zero while one does).
	unoffered time.Time
}

type job struct {
	Job
	class   string // Class.Key
	machine string // "" while no machine has it
	seen    time.Time
	// waitLogged: the log said once that no machine has room for it.
	waitLogged bool
}

type machine struct {
	name  string
	start string
	seen  time.Time
	// speed is the measured speed the machine told last (Poll.Speed), 0 while unknown.
	speed float64
	// offers by Class.Key, as of the last poll.
	offers map[string]Offer
	// refused by class name: why the coordinator does not take the class from this machine.
	refused map[string]string
	fresh   bool
	seq     int64
	news    []News
	pending map[string]*News // by Class.Key, not yet in news
	// sent is the share last told per Class.Key: assigned and available.
	sent map[string][2]int
	// runners maps the runners whose configuration the machine fetched to their Class.Key.
	runners map[string]string
	wake    chan struct{}
	// told are the versions the last answer carried (Coordinator.Versions): a poll is answered
	// at once only for versions the machine was not told yet, so a machine that cannot read
	// them does not poll without pause.
	told Versions
	// behindSince is since when the machine's configuration is behind the coordinator's (zero
	// while it is not): it reads the new one and starts anew with it in a moment.
	behindSince time.Time
}

// New creates a coordinator. Listeners of the classes run with ctx; when it ends, they end.
func New(ctx context.Context, gh GitHub, log *slog.Logger) *Coordinator {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return &Coordinator{gh: gh, log: log, ctx: ctx, now: time.Now, classes: map[string]*class{}, machines: map[string]*machine{},
		epoch: hex.EncodeToString(b)}
}

// SetClock replaces the clock (tests).
func (c *Coordinator) SetClock(now func() time.Time) { c.now = now }

// Run sweeps out silent machines and forgotten jobs until ctx ends.
func (c *Coordinator) Run(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.mu.Lock()
			c.settle()
			c.mu.Unlock()
		}
	}
}

// weight is how much the coordinator prefers machine m for class key: its speed against the
// mean of the machines that offer the class and told theirs, times its preference factor. A
// machine that has not measured its speed counts as average.
func (c *Coordinator) weight(m *machine, key string, o Offer) float64 {
	f := 1.0
	if o.Preference != nil {
		f = max(0, *o.Preference)
	}
	if m.speed <= 0 {
		return f
	}
	sum, n := 0.0, 0
	for _, x := range c.machines {
		if _, ok := x.offers[key]; ok && x.speed > 0 {
			sum += x.speed
			n++
		}
	}
	return f * m.speed / (sum / float64(n))
}

func (c *Coordinator) machine(name string) *machine {
	m, ok := c.machines[name]
	if !ok {
		m = &machine{name: name, offers: map[string]Offer{}, sent: map[string][2]int{}, runners: map[string]string{},
			pending: map[string]*News{}, wake: make(chan struct{}, 1)}
		c.machines[name] = m
	}
	return m
}

// Wake answers every waiting poll at once, with the versions now (Versions): the configuration
// or the overrides changed.
func (c *Coordinator) Wake() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.machines {
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
}

// versions are the coordinator's versions for host, nil without Versions. Called without c.mu:
// the store behind it has its own lock.
func (c *Coordinator) versions(host string) *Versions {
	if c.Versions == nil {
		return nil
	}
	v := c.Versions(host)
	return &v
}

// Poll takes a machine's poll and returns the news for it, waiting up to wait for some.
func (c *Coordinator) Poll(ctx context.Context, host string, p Poll, wait time.Duration) Answer {
	vs := c.versions(host)
	c.mu.Lock()
	m := c.machine(host)
	if p.Start != m.start {
		if m.start != "" {
			c.log.Info("machine started anew, its open jobs are sent again", "host", host)
		}
		c.restart(m, p.Start)
	}
	behind := vs != nil && p.Versions != nil && vs.Behind(*p.Versions) && *vs != m.told
	if p.Epoch == c.epoch {
		m.news = slices.DeleteFunc(m.news, func(n News) bool { return n.Seq <= p.Ack })
	}
	m.seen = c.now()
	m.fresh = len(m.news) == 0
	m.speed = p.Speed
	c.offer(m, p.Classes, p.Leaving, c.lagging(m, vs, p.Versions))
	c.settle()
	if len(m.news) == 0 && wait > 0 && !p.Leaving && !behind {
		ch := m.wake
		c.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-ch:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
		vs = c.versions(host)
		c.mu.Lock()
		// A poll that waited long counts as a sign of life too.
		m.seen = c.now()
	}
	a := Answer{Epoch: c.epoch, News: slices.Clone(m.news), Classes: map[string]ClassState{}, Versions: vs}
	if vs != nil {
		m.told = *vs
	}
	for _, o := range m.offers {
		a.Classes[o.Name] = ClassState{Offline: c.classes[o.Key()].offline}
	}
	for name, why := range m.refused {
		a.Classes[name] = ClassState{Offline: why}
	}
	c.mu.Unlock()
	return a
}

// restart forgets what the machine was told: it starts over, so its waiting jobs are told again.
func (c *Coordinator) restart(m *machine, start string) {
	m.start, m.told = start, Versions{}
	m.news, m.pending, m.sent, m.fresh = nil, map[string]*News{}, map[string][2]int{}, false
	for key, cl := range c.classes {
		for _, j := range cl.jobs {
			if j.machine == m.name && j.Runner == "" {
				c.note(m, key).Queued = append(c.note(m, key).Queued, j.Job)
			}
		}
	}
}

// configGrace is how long a machine whose configuration is behind the coordinator's may still
// offer the classes of its old one without being refused: it hears of the new one with the
// answer and starts anew with it within seconds. Refusing meanwhile only raised attention for
// a change that was on its way (a class taken out of the configuration).
const configGrace = 2 * time.Minute

// lagging says whether the machine's configuration is behind the coordinator's since less than
// configGrace. vs are the coordinator's versions, known the machine's; either may be nil. The
// caller holds c.mu.
func (c *Coordinator) lagging(m *machine, vs, known *Versions) bool {
	if vs == nil || known == nil || vs.Config == "" || known.Config == "" || vs.Config == known.Config {
		m.behindSince = time.Time{}
		return false
	}
	now := c.now()
	if m.behindSince.IsZero() {
		m.behindSince = now
	}
	return now.Sub(m.behindSince) < configGrace
}

// offer takes the classes a machine offers now. While lagging (its configuration is behind,
// Coordinator.lagging), a class its configuration in the coordinator lacks or that differs from
// the coordinated one is left out without being refused: the machine drops or fixes it when it
// starts anew with the new configuration.
func (c *Coordinator) offer(m *machine, offers []Offer, leaving, lagging bool) {
	old, before := m.offers, m.refused
	m.offers, m.refused = map[string]Offer{}, map[string]string{}
	if leaving {
		offers = nil
	}
	var allowed map[string]bool
	known := false
	if c.Allowed != nil && len(offers) > 0 {
		allowed, known = c.Allowed(m.name)
	}
	for _, o := range offers {
		key := o.Key()
		if known && !allowed[key] {
			if lagging {
				c.keepRefused(m, o.Name, before)
				continue
			}
			m.refused[o.Name] = "the machine's configuration in the coordinator has no such class"
			c.refusedEntry(m, o.Class, before)
			continue
		}
		cl, ok := c.classes[key]
		if !ok {
			if err := c.checkNew(o.Class); err != nil {
				m.refused[o.Name] = err.Error()
				c.refusedEntry(m, o.Class, before)
				continue
			}
			cl = &class{spec: o.Class, jobs: map[int64]*job{}, ended: map[string]time.Time{}, told: -1}
			c.classes[key] = cl
		}
		if cl.stop == nil {
			c.log.Info("coordinating a class", "class", o.Name, "repo", o.Repo, "labels", o.Labels, "from", m.name)
			cl.offline, cl.told = "connecting to GitHub", -1
			lctx, stop := context.WithCancel(c.ctx)
			cl.stop = stop
			go c.gh.Listen(lctx, o.Class, &handle{c: c, key: key})
		}
		if why := differs(cl.spec, o.Class); why != "" {
			if lagging {
				c.keepRefused(m, o.Name, before)
				continue
			}
			if _, had := old[key]; had || m.refused[o.Name] == "" {
				c.log.Warn("class refused: it differs from the same class of another machine", "host", m.name, "class", o.Name, "differs", why)
			}
			m.refused[o.Name] = "the class differs from the coordinated one (" + why + ")"
			c.refusedEntry(m, o.Class, before)
			continue
		}
		m.offers[key] = o
	}
	for key := range old {
		if _, ok := m.offers[key]; !ok {
			c.release(m, key)
		}
	}
}

// checkNew refuses a class the coordinator cannot set up.
func (c *Coordinator) checkNew(o Class) error {
	if o.Name == "" || o.Repo == "" {
		return fmt.Errorf("class without name or repository")
	}
	return nil
}

// differs names what makes two classes of the same name and repository different scale sets.
func differs(a, b Class) string {
	switch {
	case !slices.Equal(a.Labels, b.Labels):
		return "labels"
	case a.RunnerGroup != b.RunnerGroup:
		return "runner group"
	}
	return ""
}

// release gives the waiting jobs of a class back from a machine that no longer offers it.
func (c *Coordinator) release(m *machine, key string) {
	cl := c.classes[key]
	if cl == nil {
		return
	}
	for _, j := range cl.jobs {
		if j.machine == m.name && j.Runner == "" {
			j.machine = ""
			e := c.jobEntry(EntryReturned, cl, j.Job)
			e.From, e.Reason = m.name, "the node no longer offers the class"
			c.record(e)
		}
	}
	delete(m.sent, key)
}

// note is the news for a machine about a class that settle sends.
func (c *Coordinator) note(m *machine, key string) *News {
	n, ok := m.pending[key]
	if !ok {
		n = &News{Class: c.classes[key].spec.Name}
		m.pending[key] = n
	}
	return n
}

// settle hands out the jobs and sends every machine what changed for it. The caller holds c.mu.
func (c *Coordinator) settle() {
	now := c.now()
	for _, m := range c.machines {
		if len(m.offers) > 0 && now.Sub(m.seen) > machineGone {
			c.log.Warn("machine silent, its waiting jobs go to others", "host", m.name, "since", m.seen)
			c.record(Entry{Kind: EntrySilent, Node: m.name, Reason: "no poll since " + m.seen.UTC().Format(time.RFC3339)})
			for key := range m.offers {
				c.release(m, key)
			}
			m.offers, m.fresh = map[string]Offer{}, false
		}
	}
	for key, cl := range c.classes {
		for id, j := range cl.jobs {
			if now.Sub(j.seen) > jobForget {
				delete(cl.jobs, id)
				c.log.Warn("job forgotten, nothing heard of it for long", "class", key, "request", id)
			}
		}
		for r, at := range cl.ended {
			if now.Sub(at) > 10*time.Minute {
				delete(cl.ended, r)
			}
		}
	}
	// A class no machine offers any more stops its listener: its scale set's session would hold
	// jobs GitHub then gives no other scale set, while no machine is there to run them.
	for key, cl := range c.classes {
		if cl.stop == nil {
			continue
		}
		offered := false
		for _, m := range c.machines {
			if _, ok := m.offers[key]; ok {
				offered = true
				break
			}
		}
		switch {
		case offered || len(cl.jobs) > 0:
			cl.unoffered = time.Time{}
		case cl.unoffered.IsZero():
			cl.unoffered = now
		case now.Sub(cl.unoffered) > classUnoffered:
			c.log.Info("no machine offers the class any more, its listener stops", "class", cl.spec.Name)
			c.record(Entry{Kind: EntryClassOff, Class: cl.spec.Name, Repo: cl.spec.Repo, Reason: "no node offers it any more"})
			cl.stop()
			cl.stop, cl.unoffered, cl.offline = nil, time.Time{}, "no machine offers it"
		}
	}
	var waiting []Waiting
	for key, cl := range c.classes {
		for _, j := range cl.jobs {
			if j.Runner == "" {
				waiting = append(waiting, Waiting{Request: j.Request, Class: key, QueuedAt: j.QueuedAt, Machine: j.machine})
			}
		}
	}
	var places []Place
	for _, m := range c.machines {
		for key, o := range m.offers {
			places = append(places, Place{Machine: m.name, Class: key, Priority: o.Priority, Room: o.Room, Start: o.Start,
				Idle: min(o.Idle, o.Start), Stuck: o.Stuck, Weight: c.weight(m, key, o), Fresh: m.fresh})
		}
	}
	for _, mv := range Assign(waiting, places) {
		for key, cl := range c.classes {
			j, ok := cl.jobs[mv.Request]
			if !ok || j.Runner != "" {
				continue
			}
			to := c.machines[mv.To]
			e := c.jobEntry(EntryAssigned, cl, j.Job)
			e.Node, e.Reason = mv.To, mv.Why
			if j.machine != "" {
				c.log.Info("job moves to a machine that starts it at once", "class", cl.spec.Name, "request", j.Request,
					"from", j.machine, "to", mv.To)
				e.Kind, e.From = EntryMoved, j.machine
			} else {
				c.log.Info("job handed to a machine", "class", cl.spec.Name, "request", j.Request, "job", j.Name, "to", mv.To)
			}
			c.record(e)
			j.machine = mv.To
			j.waitLogged = false
			n := c.note(to, key)
			n.Queued = append(n.Queued, j.Job)
			to.fresh = false
			break
		}
	}
	for key, cl := range c.classes {
		for _, j := range cl.jobs {
			if j.machine == "" && j.Runner == "" && !j.waitLogged {
				j.waitLogged = true
				c.log.Info("job waits: no machine has room for it now", "class", cl.spec.Name, "request", j.Request,
					"job", j.Name, "offers", c.offersOf(key))
				e := c.jobEntry(EntryWaits, cl, j.Job)
				e.Reason = c.whyWaiting(key)
				c.record(e)
			}
		}
	}
	for _, m := range c.machines {
		for key := range m.offers {
			share := [2]int{c.assigned(m, key), c.unheld(key)}
			if _, ok := m.pending[key]; !ok && m.sent[key] == share {
				continue
			}
			n := c.note(m, key)
			n.Assigned, n.Available = share[0], share[1]
			m.sent[key] = share
		}
		for key, n := range m.pending {
			if _, ok := m.offers[key]; !ok && len(n.Started)+len(n.Ended) == 0 {
				continue
			}
			m.seq++
			n.Seq = m.seq
			m.news = append(m.news, *n)
		}
		clear(m.pending)
		if len(m.news) > maxNews {
			c.log.Warn("machine fetches no news, it starts over", "host", m.name)
			c.restart(m, "")
		}
		if len(m.news) > 0 {
			select {
			case m.wake <- struct{}{}:
			default:
			}
		}
	}
}

// assigned is the machine's share of a class: its jobs, waiting and running, and the busy runners
// whose job the coordinator does not know (they ran before it started).
func (c *Coordinator) assigned(m *machine, key string) int {
	n := 0
	known := map[string]bool{}
	for _, j := range c.classes[key].jobs {
		if j.machine == m.name {
			n++
		}
		if j.Runner != "" {
			known[j.Runner] = true
		}
	}
	for _, r := range m.offers[key].Busy {
		if _, gone := c.classes[key].ended[r]; !known[r] && !gone {
			n++
		}
	}
	return n
}

// unheld is the number of a class's jobs no machine has: GitHub's and the coordinator's.
func (c *Coordinator) unheld(key string) int {
	cl := c.classes[key]
	n := cl.available
	for _, j := range cl.jobs {
		if j.machine == "" {
			n++
		}
	}
	return n
}

// owner is the machine of a runner: the one that fetched its configuration, or the one its name
// says (<class>-<machine>-<suffix>, manager.Manager), after a restart of the coordinator.
func (c *Coordinator) owner(key, runner string) string {
	if runner == "" {
		return ""
	}
	for _, m := range c.machines {
		if m.runners[runner] == key {
			return m.name
		}
	}
	cl := c.classes[key]
	rest, ok := strings.CutPrefix(runner, cl.spec.Name+"-")
	if !ok {
		return ""
	}
	i := strings.LastIndexByte(rest, '-')
	if i <= 0 {
		return ""
	}
	if m, ok := c.machines[rest[:i]]; ok {
		return m.name
	}
	return ""
}

// handle is the listener of one class.
type handle struct {
	c   *Coordinator
	key string
}

func (h *handle) Capacity() int {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	cl := c.classes[h.key]
	room, held, unheld := 0, len(cl.jobs), 0
	for _, j := range cl.jobs {
		if j.machine == "" {
			unheld++
		}
	}
	rooms := map[string]int{}
	offered := false
	for _, m := range c.machines {
		o, ok := m.offers[h.key]
		if !ok {
			continue
		}
		offered = true
		room += o.Room
		rooms[m.name] = o.Room
		held += c.assigned(m, h.key) - c.jobsOn(m, h.key)
	}
	// The jobs GitHub holds back (its statistics) count too: while every machine is full, the
	// coordinator still takes them, keeps them in the order of priority and queue time, and
	// hands the most urgent one out when a machine has room. Left at GitHub, it would not know
	// them, and GitHub would offer whichever class had room first. Not while no machine offers
	// the class: the listener is about to stop, and jobs it took would wait for nobody.
	n := held + max(0, room-unheld)
	if offered {
		n += cl.available
	}
	if n != cl.told {
		c.log.Info("capacity told to GitHub", "class", cl.spec.Name, "capacity", n, "held", held, "unheld", unheld,
			"room", rooms, "available", cl.available)
		cl.told = n
	}
	return n
}

// offersOf describes what each machine offers of a class, for the log. The caller holds c.mu.
func (c *Coordinator) offersOf(key string) []string {
	var out []string
	for _, m := range c.machines {
		if o, ok := m.offers[key]; ok {
			out = append(out, fmt.Sprintf("%s room=%d start=%d stuck=%d fresh=%v", m.name, o.Room, o.Start, o.Stuck, m.fresh))
		} else if why, ok := m.refused[c.classes[key].spec.Name]; ok {
			out = append(out, m.name+" refused: "+why)
		}
	}
	sort.Strings(out)
	return out
}

// jobsOn counts the coordinator's jobs of a class on a machine.
func (c *Coordinator) jobsOn(m *machine, key string) int {
	n := 0
	for _, j := range c.classes[key].jobs {
		if j.machine == m.name {
			n++
		}
	}
	return n
}

func (h *handle) Connected() {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	cl := h.c.classes[h.key]
	if cl.offline != "" {
		h.c.record(Entry{Kind: EntryClassOn, Class: cl.spec.Name, Repo: cl.spec.Repo})
	}
	cl.offline = ""
}

func (h *handle) Disconnected(reason string) {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if reason == "" {
		reason = "no session with GitHub"
	}
	cl := h.c.classes[h.key]
	if cl.offline != reason {
		h.c.record(Entry{Kind: EntryClassOff, Class: cl.spec.Name, Repo: cl.spec.Repo, Reason: reason})
	}
	cl.offline = reason
}

func (h *handle) Acquired(jobs []Job) {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	cl := c.classes[h.key]
	for _, j := range jobs {
		if old, ok := cl.jobs[j.Request]; ok {
			old.seen = c.now()
			continue
		}
		cl.jobs[j.Request] = &job{Job: j, class: h.key, seen: c.now()}
		c.record(c.jobEntry(EntrySeen, cl, j))
	}
	c.settle()
}

func (h *handle) Started(jobs []Job) {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	cl := c.classes[h.key]
	for _, s := range jobs {
		owner := c.owner(h.key, s.Runner)
		j, ok := cl.jobs[s.Request]
		if !ok {
			// A job of an earlier session: it takes the place of one without details.
			c.dropUnknown(cl, 1, owner)
			j = &job{Job: s, class: h.key, machine: owner}
			cl.jobs[s.Request] = j
		}
		j.seen = c.now()
		j.Runner = s.Runner
		if owner == "" {
			c.log.Warn("job started on a runner of no known machine", "class", cl.spec.Name, "runner", s.Runner)
			continue
		}
		if j.machine != owner {
			// The runner the owner started for another job took this one: GitHub gives a job to
			// any idle runner of the scale set. The owner's other job goes where this one was.
			for _, o := range cl.jobs {
				if o.machine == owner && o.Runner == "" {
					o.machine = j.machine
					if j.machine != "" {
						n := c.note(c.machines[j.machine], h.key)
						n.Queued = append(n.Queued, o.Job)
					}
					break
				}
			}
			j.machine = owner
		}
		e := c.jobEntry(EntryStarted, cl, j.Job)
		e.Node = owner
		c.record(e)
		started := s
		started.QueuedAt = j.QueuedAt
		n := c.note(c.machines[owner], h.key)
		n.Started = append(n.Started, started)
	}
	c.settle()
}

func (h *handle) Ended(jobs []Job) {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	cl := c.classes[h.key]
	for _, e := range jobs {
		to := c.owner(h.key, e.Runner)
		ended := e
		if j, ok := cl.jobs[e.Request]; ok {
			if to == "" {
				to = j.machine
			}
			ended.Name, ended.RunID, ended.QueuedAt = cmp.Or(e.Name, j.Name), cmp.Or(e.RunID, j.RunID), cmp.Or(e.QueuedAt, j.QueuedAt)
			delete(cl.jobs, e.Request)
		}
		je := c.jobEntry(EntryEnded, cl, ended)
		je.Node = to
		c.record(je)
		if m, ok := c.machines[to]; ok {
			n := c.note(m, h.key)
			n.Ended = append(n.Ended, e)
		}
		if e.Runner != "" {
			cl.ended[e.Runner] = c.now()
			for _, m := range c.machines {
				delete(m.runners, e.Runner)
			}
		}
	}
	c.settle()
}

func (h *handle) Statistics(st Stats) {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	cl := c.classes[h.key]
	cl.available = st.Available
	waiting, unknown := 0, 0
	for _, j := range cl.jobs {
		if j.Runner == "" {
			waiting++
			if j.Request < 0 {
				unknown++
			}
		}
	}
	switch {
	case st.Waiting > waiting:
		// GitHub assigned jobs it never offered: those of an earlier session, and a job that
		// comes over already acquired (by a scale set that was deleted, or that lost its session).
		// Seen on GitHub: assigned=1 with no JobAvailable message. The first runner that takes
		// one names it.
		for range st.Waiting - waiting {
			c.unknownID--
			cl.jobs[c.unknownID] = &job{Job: Job{Request: c.unknownID}, class: h.key, seen: c.now()}
		}
		c.log.Info("jobs GitHub assigned without offering them handed out without details", "class", cl.spec.Name, "count", st.Waiting-waiting)
		c.record(Entry{Kind: EntryUnknown, Class: cl.spec.Name, Repo: cl.spec.Repo, Count: st.Waiting - waiting,
			Reason: "GitHub assigned jobs it never offered; the first runner that takes one names it"})
	case st.Waiting < waiting && unknown > 0:
		c.dropUnknown(cl, min(unknown, waiting-st.Waiting), "")
	}
	c.settle()
}

// dropUnknown removes n jobs without details of a class, those of machine first.
func (c *Coordinator) dropUnknown(cl *class, n int, machine string) {
	for _, pass := range []bool{true, false} {
		for id, j := range cl.jobs {
			if n == 0 {
				return
			}
			if id < 0 && j.Runner == "" && (!pass || j.machine == machine) {
				delete(cl.jobs, id)
				n--
			}
		}
	}
}

// errRefused: the machine may not do that with the runner.
type errRefused string

func (e errRefused) Error() string { return string(e) }

// runner checks that a machine may register or release a runner of a class: it offers the class,
// and the runner carries the machine's name.
func (c *Coordinator) runner(host string, r RunnerRequest) (Class, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := Class{Name: r.Class, Repo: r.Repo}.Key()
	m, ok := c.machines[host]
	if !ok {
		return Class{}, errRefused("the machine has not polled yet")
	}
	if _, ok := m.offers[key]; !ok {
		return Class{}, errRefused("the machine does not offer class " + r.Class + " here")
	}
	if !strings.HasPrefix(r.Runner, r.Class+"-"+host+"-") || len(r.Runner) > 64 {
		return Class{}, errRefused("a runner's name is <class>-<machine>-<suffix>")
	}
	return c.classes[key].spec, nil
}

// JIT registers a machine's runner and returns its one-time configuration.
func (c *Coordinator) JIT(ctx context.Context, host string, r RunnerRequest) (string, error) {
	cl, err := c.runner(host, r)
	if err != nil {
		return "", err
	}
	jit, err := c.gh.JIT(ctx, cl, r.Runner)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if m, ok := c.machines[host]; ok {
		m.runners[r.Runner] = cl.Key()
	}
	c.mu.Unlock()
	return jit, nil
}

// Release takes back the registration of a machine's runner.
func (c *Coordinator) Release(ctx context.Context, host string, r RunnerRequest) (bool, error) {
	cl, err := c.runner(host, r)
	if err != nil {
		return false, err
	}
	busy, err := c.gh.Release(ctx, cl, r.Runner)
	if err == nil && !busy {
		c.mu.Lock()
		if m, ok := c.machines[host]; ok {
			delete(m.runners, r.Runner)
		}
		c.mu.Unlock()
	}
	return busy, err
}

// Snapshot is the coordinator's state for the status of the coordinator.
type Snapshot struct {
	Classes  []ClassSnapshot   `json:"classes"`
	Machines []MachineSnapshot `json:"machines"`
}

// ClassSnapshot is one class in Snapshot.
type ClassSnapshot struct {
	Class
	Offline   string `json:"offline,omitempty"`
	Waiting   int    `json:"waiting"`
	Running   int    `json:"running"`
	Unheld    int    `json:"unheld"`
	Available int    `json:"available"`
}

// MachineSnapshot is one machine in Snapshot.
type MachineSnapshot struct {
	Name    string            `json:"name"`
	Seen    time.Time         `json:"seen"`
	Classes []string          `json:"classes"`
	Refused map[string]string `json:"refused,omitempty"`
}

// Snapshot returns the coordinator's state.
func (c *Coordinator) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	var s Snapshot
	for _, key := range slices.Sorted(maps.Keys(c.classes)) {
		cl := c.classes[key]
		cs := ClassSnapshot{Class: cl.spec, Offline: cl.offline, Available: cl.available}
		for _, j := range cl.jobs {
			switch {
			case j.Runner != "":
				cs.Running++
			case j.machine == "":
				cs.Unheld++
			default:
				cs.Waiting++
			}
		}
		s.Classes = append(s.Classes, cs)
	}
	for _, name := range slices.Sorted(maps.Keys(c.machines)) {
		m := c.machines[name]
		ms := MachineSnapshot{Name: name, Seen: m.seen, Refused: m.refused}
		for _, o := range m.offers {
			ms.Classes = append(ms.Classes, o.Name)
		}
		slices.Sort(ms.Classes)
		s.Machines = append(s.Machines, ms)
	}
	return s
}

// keepRefused leaves a class out while the machine is lagging: a refusal it had stays as it
// was, so it neither ends nor starts anew in the journal.
func (c *Coordinator) keepRefused(m *machine, name string, before map[string]string) {
	if why, ok := before[name]; ok {
		m.refused[name] = why
	}
}

// refusedEntry records that the coordinator refuses a class of a node, once while it does.
func (c *Coordinator) refusedEntry(m *machine, o Class, before map[string]string) {
	if before[o.Name] != m.refused[o.Name] {
		c.record(Entry{Kind: EntryRefused, Class: o.Name, Repo: o.Repo, Node: m.name, Reason: m.refused[o.Name]})
	}
}
