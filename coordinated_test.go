package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/central"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/dispatch"
	"github.com/coolcow/arsch/internal/ghapp"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/view"
)

// coordFake is GitHub for the coordinator: it keeps the listeners and registers every runner.
type coordFake struct {
	mu        sync.Mutex
	listeners map[string]dispatch.Listener
}

func (f *coordFake) Listen(ctx context.Context, c dispatch.Class, l dispatch.Listener) {
	f.mu.Lock()
	f.listeners[c.Name] = l
	f.mu.Unlock()
	l.Connected()
	<-ctx.Done()
}

func (f *coordFake) JIT(_ context.Context, _ dispatch.Class, runner string) (string, error) {
	return "jit:" + runner, nil
}

func (f *coordFake) Release(context.Context, dispatch.Class, string) (bool, error) { return false, nil }

func (f *coordFake) listener(class string) dispatch.Listener {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listeners[class]
}

// dockerFake runs no containers, it only remembers them.
type dockerFake struct {
	mu      sync.Mutex
	running map[string][]string
}

func (d *dockerFake) Start(_ context.Context, c config.Class, name, jit string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if jit != "jit:"+name {
		return io.ErrUnexpectedEOF
	}
	d.running[c.Name] = append(d.running[c.Name], name)
	return nil
}

func (d *dockerFake) Remove(_ context.Context, name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for c, names := range d.running {
		for i, n := range names {
			if n == name {
				d.running[c] = append(names[:i:i], names[i+1:]...)
			}
		}
	}
	return nil
}

func (d *dockerFake) Running(context.Context) (map[string][]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string][]string{}
	for c, n := range d.running {
		out[c] = append([]string(nil), n...)
	}
	return out, nil
}

func (d *dockerFake) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, names := range d.running {
		n += len(names)
	}
	return n
}

func (d *dockerFake) names() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, names := range d.running {
		out = append(out, names...)
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for: " + what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCoordinatedMachinesShareTheJobsOfOneScaleSet(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gh := &coordFake{listeners: map[string]dispatch.Listener{}}
	coord := dispatch.New(ctx, gh, log)
	srv := httptest.NewServer(&dispatch.Handler{C: coord, Log: log, Wait: 200 * time.Millisecond,
		Auth: func(r *http.Request) (string, int) {
			host, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer token-of-")
			if !ok {
				return "", http.StatusUnauthorized
			}
			return host, http.StatusOK
		}})
	defer srv.Close()

	// Two machines with room for one e2e runner each.
	machine := func(name string) *dockerFake {
		raw := `{"name":"` + name + `","coordinated":true,"report":{"url":"` + srv.URL + `/api/report"},"classes":[
		 {"name":"e2e","repo":"https://github.com/example-org/app","labels":["e2e"],"weight":2,"memoryMB":1024,"priority":3,"runner":{"image":"i","command":["/run.sh"]}}]}`
		host, err := config.Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		cl, err := newCoordinated(host, "token-of-"+name, log)
		if err != nil {
			t.Fatal(err)
		}
		docker := &dockerFake{running: map[string][]string{}}
		mgr := manager.New(host, capacity.Capacity{CPUs: 2, MemoryMB: 4096}, docker, cl.jit, log)
		mgr.Release = cl.release
		mgr.Coordinated = map[string]bool{"e2e": true}
		cl.mgr = mgr
		go cl.run(ctx)
		go func() { _ = mgr.Run(ctx, time.Hour) }()
		return docker
	}
	a, b := machine("a"), machine("b")
	eventually(t, "the coordinator listens", func() bool { return gh.listener("e2e") != nil })
	l := gh.listener("e2e")
	eventually(t, "both machines offer room", func() bool { return l.Capacity() == 2 })

	l.Acquired([]dispatch.Job{{Request: 1, Name: "e2e 1", QueuedAt: time.Now()}, {Request: 2, Name: "e2e 2", QueuedAt: time.Now()}})
	eventually(t, "one runner on each machine", func() bool { return a.count() == 1 && b.count() == 1 })
	if !strings.HasPrefix(a.names()[0], "e2e-a-") || !strings.HasPrefix(b.names()[0], "e2e-b-") {
		t.Fatalf("runner names %v %v", a.names(), b.names())
	}
	if got := l.Capacity(); got != 2 {
		t.Fatalf("capacity %d with both machines full, want 2 (their jobs)", got)
	}

	// The runners take the jobs, a's job ends: a has room again and gets the next one.
	ra, rb := a.names()[0], b.names()[0]
	l.Started([]dispatch.Job{{Request: 1, Runner: ra}, {Request: 2, Runner: rb}})
	l.Ended([]dispatch.Job{{Request: 1, Runner: ra, Result: "succeeded"}})
	eventually(t, "a's runner removed", func() bool { return a.count() == 0 })
	eventually(t, "a has room again", func() bool { return l.Capacity() == 2 })
	l.Acquired([]dispatch.Job{{Request: 3, Name: "e2e 3", QueuedAt: time.Now()}})
	eventually(t, "a runs the next job", func() bool { return a.count() == 1 && b.count() == 1 })
}

func TestCoordinatorScaleSetIsNamedLikeTheClass(t *testing.T) {
	fake := &fakeScaleSets{groups: map[string]int{}, sets: map[string]*scaleset.RunnerScaleSet{}, nextID: 40,
		runners: map[string]int{}, working: map[int]bool{}}
	c := &coordGitHub{log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		connect: func(string) (scaleSets, error) { return fake, nil }}
	cl := dispatch.Class{Name: "e2e", Repo: "https://github.com/example-org/app", Labels: []string{"e2e"}, RunnerGroup: "default"}
	g, cc := c.of(cl)
	client, _ := g.client(cl.Repo)
	if _, err := g.ensureScaleSet(context.Background(), client, cc); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.sets["e2e"]; !ok {
		t.Fatalf("scale sets %v", fake.sets)
	}
	jit, err := c.JIT(context.Background(), cl, "e2e-a-1")
	if err != nil || jit != "jit-of-e2e-a-1" {
		t.Fatalf("%q %v", jit, err)
	}
}

func TestCoordinatedMachineNeedsNoGitHubSignIn(t *testing.T) {
	host, err := config.Parse([]byte(`{"name":"a","coordinated":true,"report":{"url":"https://o.example/api/report"},"classes":[
	 {"name":"e2e","repo":"https://github.com/example-org/app","labels":["e2e"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(host.TokenEnv, "")
	s, err := newSignIn(host, true)
	if err != nil || s.token != "" || s.app != nil || s.broker != nil {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := config.Parse([]byte(`{"name":"a","coordinated":true,"classes":[
	 {"name":"e2e","repo":"https://github.com/example-org/app","labels":["e2e"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}}]}`)); err == nil {
		t.Fatal("coordinated without report accepted")
	}
}

func TestCoordinatorAllowsTheClassesOfTheCentralConfiguration(t *testing.T) {
	store, err := central.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutHost("box", []byte(`{"coordinated": true, "classes": [{"name": "web", "repo": "https://github.com/example-org/web", "labels": ["x"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}]}`), "admin"); err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	allowed := allowedClasses(store, false, discard)
	keys, known := allowed("box")
	if !known || !keys[dispatch.Class{Name: "web", Repo: "https://github.com/example-org/web"}.Key()] || len(keys) != 1 {
		t.Fatalf("box: %v %v", keys, known)
	}
	// Without ownConfigNodes, a node the coordinator keeps no configuration for offers nothing:
	// a stolen or invented token claims no jobs.
	if keys, known := allowed("own-host-json"); !known || len(keys) != 0 {
		t.Fatalf("a node with its own host.json may offer %v (known %v)", keys, known)
	}
	if _, known := allowedClasses(store, true, discard)("own-host-json"); known {
		t.Fatal("with ownConfigNodes, a node with its own host.json was limited")
	}
}

func TestTokensOnlyForTheRepositoriesOfTheCentralConfiguration(t *testing.T) {
	store, err := central.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutHost("box", []byte(`{"overrides": {"repo": "example-org/Runner-Config"}, "classes": [{"name": "web", "repo": "https://github.com/example-org/Web", "labels": ["x"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}]}`), "admin"); err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	allowed := allowedRepos(store, false, discard)
	for _, c := range []struct {
		host, purpose string
		repos         []string
		want          bool
	}{
		{"box", ghapp.PurposeRunners, []string{"example-org/web"}, true},
		{"box", ghapp.PurposeRunners, []string{"example-org/web", "example-org/other"}, false},
		{"box", ghapp.PurposeRunners, []string{"example-org/runner-config"}, false},
		{"box", ghapp.PurposeRead, []string{"example-org/runner-config"}, true},
		{"box", ghapp.PurposeRead, []string{"example-org/web"}, false},
		{"stranger", ghapp.PurposeRunners, []string{"example-org/web"}, false},
	} {
		if ok, why := allowed(c.host, c.purpose, c.repos); ok != c.want {
			t.Errorf("%s %s %v: %v (%s), want %v", c.host, c.purpose, c.repos, ok, why, c.want)
		}
	}
	if ok, _ := allowedRepos(store, true, discard)("stranger", ghapp.PurposeRunners, []string{"example-org/web"}); !ok {
		t.Error("with ownConfigNodes, a node with its own host.json got no token")
	}
}

// The coordinator's App has no repository of its own (central.go builds it from view.json): it
// must find the installation of each class's repository, for every owner it serves.
func TestCoordinatorFindsTheInstallationOfEachClassRepository(t *testing.T) {
	key, err := os.ReadFile(writeKey(t))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	asked := map[string]int{}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/example-org/app/installation":
			_, _ = w.Write([]byte(`{"id": 7}`))
		case "/repos/other-org/tool/installation":
			_, _ = w.Write([]byte(`{"id": 8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer gh.Close()
	app, err := ghapp.New("Iv1.abc", 0, key)
	if err != nil {
		t.Fatal(err)
	}
	app.API = gh.URL
	c := &coordGitHub{app: app, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, repo := range []string{"https://github.com/example-org/app", "https://github.com/other-org/tool", "https://github.com/example-org/app2"} {
		g, _ := c.of(dispatch.Class{Name: "e2e", Repo: repo, Labels: []string{"e2e"}, RunnerGroup: "default"})
		if _, err := g.client(repo); err != nil {
			if repo == "https://github.com/example-org/app2" {
				t.Fatalf("a second repository of a known owner: %v", err)
			}
			t.Fatalf("%s: %v", repo, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// Asked once per owner: example-org's installation is remembered for app2.
	if asked["/repos/example-org/app/installation"] != 1 || asked["/repos/other-org/tool/installation"] != 1 || len(asked) != 2 {
		t.Fatalf("asked GitHub %v", asked)
	}
}

func TestTheUpdaterMayOnlyReadItsRepository(t *testing.T) {
	su := &view.SelfUpdate{Updater: "updater", Repo: "example-org/Scheduler"}
	next := func(string, string, []string) (bool, string) { return true, "" }
	allowed := updaterReads(su, next)
	if ok, _ := allowed("updater", ghapp.PurposeRead, []string{"example-org/scheduler"}); !ok {
		t.Fatal("the updater may not read its repository")
	}
	for _, c := range []struct {
		purpose string
		repos   []string
	}{
		{ghapp.PurposeRunners, []string{"example-org/scheduler"}},
		{ghapp.PurposeRead, []string{"example-org/web"}},
		{ghapp.PurposeRead, []string{"example-org/scheduler", "example-org/web"}},
	} {
		if ok, _ := allowed("updater", c.purpose, c.repos); ok {
			t.Errorf("the updater got %s %v", c.purpose, c.repos)
		}
	}
	if ok, _ := allowed("build-1", ghapp.PurposeRunners, []string{"example-org/web"}); !ok {
		t.Fatal("a node is not asked the usual way")
	}
	if ok, _ := updaterReads(nil, next)("updater", ghapp.PurposeRunners, nil); !ok {
		t.Fatal("without selfUpdate a node called updater is a node like any other")
	}
}

// A node whose configuration is behind the coordinator's (a class was just taken out of it)
// still offers the old classes until it starts anew with the new one. The coordinator neither
// takes nor refuses the class meanwhile, and the node starts no runner of it, so nothing fails
// and nothing raises attention.
func TestNodeBehindItsConfigurationRaisesNoAlarm(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gh := &coordFake{listeners: map[string]dispatch.Listener{}}
	coord := dispatch.New(ctx, gh, log)
	app := dispatch.Class{Name: "e2e", Repo: "https://github.com/example-org/app"}
	coord.Allowed = func(string) (map[string]bool, bool) { return map[string]bool{app.Key(): true}, true }
	coord.Versions = func(string) dispatch.Versions { return dispatch.Versions{Config: "new"} }
	srv := httptest.NewServer(&dispatch.Handler{C: coord, Log: log, Wait: 200 * time.Millisecond,
		Auth: func(*http.Request) (string, int) { return "a", http.StatusOK }})
	defer srv.Close()

	raw := `{"name":"a","coordinated":true,"report":{"url":"` + srv.URL + `/api/report"},"classes":[
	 {"name":"e2e","repo":"https://github.com/example-org/app","labels":["e2e"],"weight":1,"memoryMB":512,"priority":3,"warm":1,"runner":{"image":"i","command":["/run.sh"]}},
	 {"name":"gone","repo":"https://github.com/example-org/app","labels":["gone"],"weight":1,"memoryMB":512,"priority":3,"warm":1,"runner":{"image":"i","command":["/run.sh"]}}]}`
	host, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	cl, err := newCoordinated(host, "token-of-a", log)
	if err != nil {
		t.Fatal(err)
	}
	cl.push = newPushed()
	cl.push.knownConfig = func() string { return "old" }
	docker := &dockerFake{running: map[string][]string{}}
	mgr := manager.New(host, capacity.Capacity{CPUs: 4, MemoryMB: 4096}, docker, cl.jit, log)
	mgr.Release = cl.release
	mgr.Coordinated = map[string]bool{"e2e": true, "gone": true}
	cl.mgr = mgr
	go cl.run(ctx)
	go func() { _ = mgr.Run(ctx, 50*time.Millisecond) }()

	eventually(t, "a warm runner of e2e", func() bool { return docker.count() == 1 && strings.HasPrefix(docker.names()[0], "e2e-") })
	time.Sleep(300 * time.Millisecond)
	if n := docker.count(); n != 1 {
		t.Fatalf("runners %v: none of the class on its way out", docker.names())
	}
	for _, e := range coord.Journal(0).Entries {
		if e.Kind == dispatch.EntryRefused {
			t.Fatalf("refused: %+v", e)
		}
	}
	for _, e := range mgr.State().Events {
		if e.Kind == manager.EventBackoff {
			t.Fatalf("backoff: %+v", e)
		}
	}
}
