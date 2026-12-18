package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHub records the listeners and registers runners.
type fakeGitHub struct {
	mu        sync.Mutex
	listeners map[string]Listener
	jits      []string
	busy      map[string]bool
	started   map[string]int // listeners started per class
	stopped   map[string]int // listeners that ended per class
}

func (f *fakeGitHub) Listen(ctx context.Context, c Class, l Listener) {
	// Connected first, so a test that finds the listener finds it connected.
	l.Connected()
	f.mu.Lock()
	if f.listeners == nil {
		f.listeners = map[string]Listener{}
	}
	f.listeners[c.Name] = l
	if f.started == nil {
		f.started, f.stopped = map[string]int{}, map[string]int{}
	}
	f.started[c.Name]++
	f.mu.Unlock()
	<-ctx.Done()
	f.mu.Lock()
	f.stopped[c.Name]++
	f.mu.Unlock()
}

func (f *fakeGitHub) counts(class string) (started, stopped int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started[class], f.stopped[class]
}

func (f *fakeGitHub) JIT(_ context.Context, c Class, runner string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jits = append(f.jits, runner)
	return "jit-" + runner, nil
}

func (f *fakeGitHub) Release(_ context.Context, _ Class, runner string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.busy[runner], nil
}

func (f *fakeGitHub) listener(t *testing.T, class string) Listener {
	t.Helper()
	for range 200 {
		f.mu.Lock()
		l := f.listeners[class]
		f.mu.Unlock()
		if l != nil {
			return l
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no listener for %s", class)
	return nil
}

var check = Class{Name: "check", Repo: "https://github.com/example-org/app", Labels: []string{"check"}, RunnerGroup: "default"}
var e2e = Class{Name: "e2e", Repo: "https://github.com/example-org/app", Labels: []string{"e2e"}, RunnerGroup: "default"}

func newTest(t *testing.T) (*Coordinator, *fakeGitHub, *time.Time) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	gh := &fakeGitHub{busy: map[string]bool{}}
	c := New(ctx, gh, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := t0
	c.SetClock(func() time.Time { return now })
	return c, gh, &now
}

// machineSim keeps a machine's acks.
type machineSim struct {
	epoch string
	name  string
	ack   int64
	start string
	news  []News
}

func (m *machineSim) poll(c *Coordinator, offers ...Offer) Answer {
	if m.start == "" {
		m.start = "s1"
	}
	a := c.Poll(context.Background(), m.name, Poll{Ack: m.ack, Epoch: m.epoch, Start: m.start, Classes: offers}, 0)
	if a.Epoch != m.epoch {
		m.epoch, m.ack = a.Epoch, 0
	}
	for _, n := range a.News {
		if n.Seq > m.ack {
			m.ack = n.Seq
			m.news = append(m.news, n)
		}
	}
	return a
}

// last is the newest news of a class.
func (m *machineSim) last(class string) (News, bool) {
	for i := len(m.news) - 1; i >= 0; i-- {
		if m.news[i].Class == class {
			return m.news[i], true
		}
	}
	return News{}, false
}

func queued(m *machineSim) []int64 {
	var ids []int64
	for _, n := range m.news {
		for _, j := range n.Queued {
			ids = append(ids, j.Request)
		}
	}
	return ids
}

func TestJobGoesToTheMachineWithRoom(t *testing.T) {
	c, gh, _ := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: check, Priority: 5, Room: 0})
	b.poll(c, Offer{Class: check, Priority: 5, Room: 1, Start: 1})
	l := gh.listener(t, "check")
	if got := l.Capacity(); got != 1 {
		t.Fatalf("capacity %d, want 1", got)
	}
	l.Acquired([]Job{{Request: 7, Name: "lint", QueuedAt: t0}})
	b.poll(c, Offer{Class: check, Priority: 5, Room: 1, Start: 1})
	a.poll(c, Offer{Class: check, Priority: 5, Room: 0})
	if ids := queued(b); len(ids) != 1 || ids[0] != 7 {
		t.Fatalf("b got %v", ids)
	}
	if ids := queued(a); len(ids) != 0 {
		t.Fatalf("a got %v", ids)
	}
	if n, _ := b.last("check"); n.Assigned != 1 || n.Available != 0 {
		t.Fatalf("b's share %+v", n)
	}

	// b starts a runner; the job starts on it and ends.
	jit, err := c.JIT(context.Background(), "b", RunnerRequest{Class: "check", Repo: check.Repo, Runner: "check-b-0001"})
	if err != nil || jit != "jit-check-b-0001" {
		t.Fatalf("%q %v", jit, err)
	}
	l.Started([]Job{{Request: 7, Runner: "check-b-0001"}})
	b.poll(c, Offer{Class: check, Priority: 5, Busy: []string{"check-b-0001"}})
	if n, _ := b.last("check"); len(n.Started) != 1 || n.Started[0].QueuedAt != t0 {
		t.Fatalf("started not told: %+v", n)
	}
	l.Ended([]Job{{Request: 7, Runner: "check-b-0001", Result: "succeeded"}})
	b.poll(c, Offer{Class: check, Priority: 5, Room: 1, Start: 1})
	if n, _ := b.last("check"); len(n.Ended) != 1 || n.Assigned != 0 {
		t.Fatalf("end not told with the share: %+v", n)
	}
}

func TestRunnerNamesCarryTheMachine(t *testing.T) {
	c, _, _ := newTest(t)
	a := &machineSim{name: "a"}
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	if _, err := c.JIT(context.Background(), "a", RunnerRequest{Class: "check", Repo: check.Repo, Runner: "check-b-0001"}); err == nil {
		t.Fatal("a registered a runner of b")
	}
	if _, err := c.JIT(context.Background(), "a", RunnerRequest{Class: "e2e", Repo: check.Repo, Runner: "e2e-a-0001"}); err == nil {
		t.Fatal("a registered a runner of a class it does not offer")
	}
}

func TestStuckJobMovesToAFreeMachine(t *testing.T) {
	c, gh, _ := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: e2e, Room: 1, Start: 1})
	l := gh.listener(t, "e2e")
	l.Acquired([]Job{{Request: 1, QueuedAt: t0}})
	a.poll(c, Offer{Class: e2e, Room: 0})           // a learns of the job
	a.poll(c, Offer{Class: e2e, Room: 0, Stuck: 1}) // its planner holds it back now
	b.poll(c, Offer{Class: e2e, Room: 1, Start: 1})
	if ids := queued(b); len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("b got %v", ids)
	}
	a.poll(c, Offer{Class: e2e, Room: 0})
	if n, _ := a.last("e2e"); n.Assigned != 0 {
		t.Fatalf("a still holds the job: %+v", n)
	}
}

func TestRunnerOfAnotherMachineTakesTheJob(t *testing.T) {
	c, gh, _ := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	b.poll(c, Offer{Class: check, Room: 1, Start: 1})
	l := gh.listener(t, "check")
	l.Acquired([]Job{{Request: 1, QueuedAt: t0}})
	a.poll(c, Offer{Class: check, Room: 0})
	b.poll(c, Offer{Class: check, Room: 1, Start: 1})
	l.Acquired([]Job{{Request: 2, QueuedAt: t0.Add(time.Second)}})
	a.poll(c, Offer{Class: check, Room: 0})
	b.poll(c, Offer{Class: check, Room: 0})
	if !(len(queued(a)) == 1 && len(queued(b)) == 1) {
		t.Fatalf("a %v b %v", queued(a), queued(b))
	}
	// b's runner takes a's job (GitHub gives any job to any idle runner of the scale set).
	ja := queued(a)[0]
	l.Started([]Job{{Request: ja, Runner: "check-b-0001"}})
	a.poll(c, Offer{Class: check})
	b.poll(c, Offer{Class: check, Busy: []string{"check-b-0001"}})
	na, _ := a.last("check")
	nb, _ := b.last("check")
	if na.Assigned != 1 || nb.Assigned != 1 {
		t.Fatalf("shares a %+v b %+v, want one each", na, nb)
	}
	if len(queued(a)) != 2 {
		t.Fatalf("a was not told of b's job: %v", queued(a))
	}
}

func TestSilentMachineGivesItsJobsBack(t *testing.T) {
	c, gh, now := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	l := gh.listener(t, "check")
	l.Acquired([]Job{{Request: 1, QueuedAt: t0}})
	b.poll(c, Offer{Class: check, Room: 0})
	*now = now.Add(2 * time.Minute)
	b.poll(c, Offer{Class: check, Room: 1, Start: 1})
	b.poll(c, Offer{Class: check, Room: 1, Start: 1})
	if ids := queued(b); len(ids) != 1 {
		t.Fatalf("b got %v", ids)
	}
}

func TestRestartedMachineHearsItsJobsAgain(t *testing.T) {
	c, gh, _ := newTest(t)
	a := &machineSim{name: "a"}
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	gh.listener(t, "check").Acquired([]Job{{Request: 1, QueuedAt: t0}})
	a.poll(c, Offer{Class: check, Room: 0})
	a2 := &machineSim{name: "a", start: "s2"}
	a2.poll(c, Offer{Class: check, Room: 0})
	if ids := queued(a2); len(ids) != 1 {
		t.Fatalf("restarted machine got %v", ids)
	}
}

func TestDifferentClassIsRefused(t *testing.T) {
	c, _, _ := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: check, Room: 1})
	other := check
	other.Labels = []string{"other"}
	ans := b.poll(c, Offer{Class: other, Room: 1})
	if !strings.Contains(ans.Classes["check"].Offline, "differs") {
		t.Fatalf("answer %+v", ans)
	}
}

func TestHandlerWaitsAndAuthenticates(t *testing.T) {
	c, gh, _ := newTest(t)
	h := &Handler{C: c, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: 2 * time.Second,
		Auth: func(r *http.Request) (string, int) {
			if r.Header.Get("Authorization") != "Bearer a" {
				return "", http.StatusUnauthorized
			}
			return "a", http.StatusOK
		}}
	srv := httptest.NewServer(h)
	defer srv.Close()
	post := func(path, token string, body any) (*http.Response, []byte) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, out
	}
	if resp, _ := post(PollPath, "x", Poll{}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if resp, _ := post(PollPath, "a", Poll{Start: "s", Classes: []Offer{{Class: check, Room: 1, Start: 1}}}); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	l := gh.listener(t, "check")
	go func() {
		time.Sleep(100 * time.Millisecond)
		l.Acquired([]Job{{Request: 3, QueuedAt: t0}})
	}()
	began := time.Now()
	resp, body := post(PollPath, "a", Poll{Start: "s", Ack: 1 << 40, Classes: []Offer{{Class: check, Room: 1, Start: 1}}})
	var a Answer
	if err := json.Unmarshal(body, &a); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if len(a.News) == 0 || time.Since(began) > 1500*time.Millisecond {
		t.Fatalf("poll did not return with the news: %s after %v", body, time.Since(began))
	}
	resp, body = post(RunnerPath, "a", RunnerRequest{Class: "check", Repo: check.Repo, Runner: "check-a-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), "jit-check-a-1") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestJobsOfAnEarlierSessionAreHandedOut(t *testing.T) {
	c, gh, _ := newTest(t)
	a := &machineSim{name: "a"}
	a.poll(c, Offer{Class: check, Room: 2, Start: 2})
	l := gh.listener(t, "check")
	l.Statistics(Stats{Waiting: 2, Initial: true})
	a.poll(c, Offer{Class: check, Room: 0})
	if n, _ := a.last("check"); n.Assigned != 2 {
		t.Fatalf("a's share %+v", n)
	}
	l.Started([]Job{{Request: 99, Runner: "check-a-1"}})
	a.poll(c, Offer{Class: check, Busy: []string{"check-a-1"}})
	if n, _ := a.last("check"); n.Assigned != 2 || len(n.Started) != 1 {
		t.Fatalf("a's share %+v", n)
	}
	l.Statistics(Stats{Waiting: 0})
	a.poll(c, Offer{Class: check, Busy: []string{"check-a-1"}})
	if n, _ := a.last("check"); n.Assigned != 1 {
		t.Fatalf("a's share %+v, want the running job only", n)
	}
}

func TestMachineOffersOnlyItsConfiguredClasses(t *testing.T) {
	c, _, _ := newTest(t)
	c.Allowed = func(host string) (map[string]bool, bool) {
		return map[string]bool{check.Key(): true}, host == "a"
	}
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	ans := a.poll(c, Offer{Class: check, Room: 1}, Offer{Class: e2e, Room: 1})
	if !strings.Contains(ans.Classes["e2e"].Offline, "configuration") || strings.Contains(ans.Classes["check"].Offline, "configuration") {
		t.Fatalf("answer %+v", ans)
	}
	if ans := b.poll(c, Offer{Class: e2e, Room: 1}); strings.Contains(ans.Classes["e2e"].Offline, "configuration") {
		t.Fatalf("b's own host.json refused: %+v", ans)
	}
}

// A class no machine offers any more stops its listener: its session would hold jobs that no
// machine runs, and GitHub gives them to no other scale set (seen on GitHub). It listens again
// once a machine offers it.
func TestListenerStopsWhenNoMachineOffersTheClass(t *testing.T) {
	c, gh, now := newTest(t)
	a, b := &machineSim{name: "a"}, &machineSim{name: "b"}
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	gh.listener(t, "check")
	_ = c.Poll(context.Background(), "a", Poll{Ack: a.ack, Epoch: a.epoch, Start: a.start, Leaving: true}, 0)
	b.poll(c)
	// Meanwhile it takes none of the jobs GitHub holds: they would wait for no machine.
	l := gh.listener(t, "check")
	l.Statistics(Stats{Available: 2})
	if got := l.Capacity(); got != 0 {
		t.Fatalf("capacity %d while no machine offers the class", got)
	}
	*now = now.Add(30 * time.Second)
	b.poll(c)
	if _, stopped := gh.counts("check"); stopped != 0 {
		t.Fatal("stopped before the grace ended")
	}
	*now = now.Add(time.Minute)
	b.poll(c)
	wait := func(what string, ok func() bool) {
		t.Helper()
		for range 200 {
			if ok() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal(what)
	}
	wait("the listener stops", func() bool { _, stopped := gh.counts("check"); return stopped == 1 })
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	wait("it listens again", func() bool { started, _ := gh.counts("check"); return started == 2 })
}

// GitHub may assign a job to the scale set without offering it (no JobAvailable): a job another
// scale set had acquired before it was deleted. Its statistics count it, and it goes to a machine.
func TestJobAssignedWithoutAnOfferIsHandedOut(t *testing.T) {
	c, gh, _ := newTest(t)
	a := &machineSim{name: "a"}
	a.poll(c, Offer{Class: check, Room: 1, Start: 1})
	l := gh.listener(t, "check")
	l.Statistics(Stats{Waiting: 0, Initial: true})
	l.Statistics(Stats{Waiting: 1})
	a.poll(c, Offer{Class: check, Room: 0})
	if n, _ := a.last("check"); n.Assigned != 1 {
		t.Fatalf("a's share %+v", n)
	}
	// Once a runner takes it, the statistics no longer count it as waiting, and nothing waits.
	l.Started([]Job{{Request: 77, Runner: "check-a-1"}})
	l.Statistics(Stats{Waiting: 0})
	if got := l.Capacity(); got != 1 {
		t.Fatalf("capacity %d, want 1 (the running job)", got)
	}
}

func TestWeightFromSpeedAndPreference(t *testing.T) {
	key := check.Key()
	half, zero := 0.5, 0.0
	c := &Coordinator{machines: map[string]*machine{
		"fast":    {name: "fast", speed: 300, offers: map[string]Offer{key: {Class: check}}},
		"slow":    {name: "slow", speed: 100, offers: map[string]Offer{key: {Class: check}}},
		"unknown": {name: "unknown", offers: map[string]Offer{key: {Class: check}}},
		"other":   {name: "other", speed: 1000, offers: map[string]Offer{}}, // offers no check: not in the mean
	}}
	for _, tc := range []struct {
		machine string
		pref    *float64
		want    float64
	}{
		{"fast", nil, 1.5},
		{"slow", nil, 0.5},
		{"unknown", nil, 1},
		{"fast", &half, 0.75},
		{"unknown", &zero, 0},
	} {
		if got := c.weight(c.machines[tc.machine], key, Offer{Class: check, Preference: tc.pref}); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.machine, got, tc.want)
		}
	}
}

// A node hears of a change of its configuration or the overrides at once: a poll behind the
// coordinator's versions is answered without waiting, and a change wakes a waiting one.
func TestPollsCarryTheVersionsAndAChangeWakesThem(t *testing.T) {
	c, _, _ := newTest(t)
	var mu sync.Mutex
	now := Versions{Config: "c1", Overrides: "o1"}
	c.Versions = func(string) Versions { mu.Lock(); defer mu.Unlock(); return now }
	poll := func(known Versions, wait time.Duration) (Answer, time.Duration) {
		start := time.Now()
		a := c.Poll(context.Background(), "box", Poll{Start: "s1", Versions: &known}, wait)
		return a, time.Since(start)
	}
	// Behind after a disruption: answered at once, with the versions to catch up to.
	a, took := poll(Versions{Config: "c0", Overrides: "o1"}, 5*time.Second)
	if took > time.Second || a.Versions == nil || *a.Versions != now {
		t.Fatalf("behind: %v %+v", took, a.Versions)
	}
	// A node still behind after it was told (its read failed) waits as usual: no poll
	// without pause.
	if _, took := poll(Versions{Config: "c0", Overrides: "o1"}, 100*time.Millisecond); took < 90*time.Millisecond {
		t.Fatalf("told and still behind, answered after %v", took)
	}
	// Up to date: the poll waits, until a change wakes it.
	got := make(chan Answer)
	go func() { a, _ := poll(now, 5*time.Second); got <- a }()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	now.Overrides = "o2"
	mu.Unlock()
	c.Wake()
	select {
	case a := <-got:
		if a.Versions == nil || a.Versions.Overrides != "o2" {
			t.Fatalf("woken: %+v", a.Versions)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a change did not wake the poll")
	}
	// A node that tells no versions, or one the coordinator does not keep, waits as before.
	if _, took := poll(Versions{Config: "", Overrides: ""}, 100*time.Millisecond); took < 90*time.Millisecond {
		t.Fatalf("a poll without versions returned after %v", took)
	}
}

// A node whose configuration is behind the coordinator's still offers the classes of the old
// one for a moment: it reads the new one and starts anew within seconds. A class the new one
// no longer has is not refused (and is no attention for the overview) during configGrace; a
// node that stays behind longer is refused as before.
func TestNodeBehindItsConfigurationIsNotRefusedForAMoment(t *testing.T) {
	c, gh, now := newTest(t)
	c.Allowed = func(string) (map[string]bool, bool) { return map[string]bool{check.Key(): true}, true }
	c.Versions = func(string) Versions { return Versions{Config: "c2"} }
	refused := func() int {
		n := 0
		for _, e := range c.Journal(0).Entries {
			if e.Kind == EntryRefused {
				n++
			}
		}
		return n
	}
	poll := func(host, config string) Answer {
		return c.Poll(context.Background(), host, Poll{Start: "s1", Versions: &Versions{Config: config},
			Classes: []Offer{{Class: check, Room: 1}, {Class: e2e, Room: 1}}}, 0)
	}
	a := poll("a", "c1")
	if _, ok := a.Classes["e2e"]; ok || refused() != 0 {
		t.Fatalf("refused while behind: %+v, %d entries", a.Classes, refused())
	}
	if _, ok := a.Classes["check"]; !ok {
		t.Fatalf("check not taken: %+v", a.Classes)
	}
	gh.listener(t, "check") // connected: it reads the clock no more
	*now = now.Add(configGrace + time.Second)
	if a := poll("a", "c1"); !strings.Contains(a.Classes["e2e"].Offline, "configuration") || refused() != 1 {
		t.Fatalf("still behind after the grace: %+v, %d entries", a.Classes, refused())
	}
	if a := poll("b", "c2"); !strings.Contains(a.Classes["e2e"].Offline, "configuration") || refused() != 2 {
		t.Fatalf("up to date: %+v, %d entries", a.Classes, refused())
	}
}

// While every machine is full, the coordinator still takes the jobs GitHub holds for the scale
// set: it knows them, and hands the most urgent one out the moment a machine has room, instead
// of whatever GitHub offers first.
func TestFullMachinesStillSeeTheQueuedJobs(t *testing.T) {
	c, gh, now := newTest(t)
	a := &machineSim{name: "a"}
	a.poll(c, Offer{Class: check, Priority: 6, Room: 0}, Offer{Class: e2e, Priority: 2, Room: 0})
	lc, le := gh.listener(t, "check"), gh.listener(t, "e2e")
	if got := lc.Capacity(); got != 0 {
		t.Fatalf("check capacity %d before any job", got)
	}
	// GitHub holds a check job and an e2e job for the scale sets and offers them only within
	// the capacity: it has to cover them although no machine has room.
	lc.Statistics(Stats{Available: 1})
	le.Statistics(Stats{Available: 1})
	if got := lc.Capacity(); got != 1 {
		t.Fatalf("check capacity %d with one job at GitHub, want 1", got)
	}
	lc.Acquired([]Job{{Request: 1, Name: "lint", QueuedAt: t0}})
	lc.Statistics(Stats{Waiting: 1})
	*now = now.Add(time.Minute)
	le.Acquired([]Job{{Request: 2, Name: "e2e", QueuedAt: t0.Add(time.Minute)}})
	le.Statistics(Stats{Waiting: 1})
	if got := lc.Capacity(); got != 1 {
		t.Fatalf("check capacity %d with its job held, want 1", got)
	}
	if ids := queued(a); len(ids) != 0 {
		t.Fatalf("a got %v while full", ids)
	}
	// Room for one job of either class: the more urgent e2e job goes first, though it came later.
	a.poll(c, Offer{Class: check, Priority: 6, Room: 0}, Offer{Class: e2e, Priority: 2, Room: 0}) // fetches the news
	a.poll(c, Offer{Class: check, Priority: 6, Room: 1, Start: 1}, Offer{Class: e2e, Priority: 2, Room: 1, Start: 1})
	if ids := queued(a); len(ids) != 1 || ids[0] != 2 {
		t.Fatalf("a got %v, want the e2e job 2", ids)
	}
}
