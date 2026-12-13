package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/actions/scaleset"
	"github.com/coolcow/actions-runner-scheduler/internal/config"
)

// fakeScaleSets is GitHub's scale set API in memory. The embedded interface is nil: a call the
// test did not expect panics.
type fakeScaleSets struct {
	scaleSets
	groups   map[string]int
	sets     map[string]*scaleset.RunnerScaleSet // by name
	nextID   int
	runners  map[string]int // registered runners: name -> id
	working  map[int]bool   // runners with a job
	removed  []int64
	jit      []string
	lookups  int
	failWith error
}

func (f *fakeScaleSets) GetRunnerGroupByName(_ context.Context, name string) (*scaleset.RunnerGroup, error) {
	id, ok := f.groups[name]
	if !ok {
		return nil, fmt.Errorf("no runner group %s", name)
	}
	return &scaleset.RunnerGroup{ID: id, Name: name}, nil
}

func (f *fakeScaleSets) GetRunnerScaleSet(_ context.Context, group int, name string) (*scaleset.RunnerScaleSet, error) {
	if s, ok := f.sets[name]; ok && s.RunnerGroupID == group {
		return s, nil
	}
	return nil, nil
}

func (f *fakeScaleSets) CreateRunnerScaleSet(_ context.Context, s *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	f.nextID++
	c := *s
	c.ID = f.nextID
	f.sets[s.Name] = &c
	return &c, nil
}

func (f *fakeScaleSets) UpdateRunnerScaleSet(_ context.Context, id int, s *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	c := *s
	c.ID = id
	f.sets[s.Name] = &c
	return &c, nil
}

func (f *fakeScaleSets) GenerateJitRunnerConfig(_ context.Context, s *scaleset.RunnerScaleSetJitRunnerSetting, id int) (*scaleset.RunnerScaleSetJitRunnerConfig, error) {
	f.jit = append(f.jit, fmt.Sprintf("%s@%d", s.Name, id))
	return &scaleset.RunnerScaleSetJitRunnerConfig{EncodedJITConfig: "jit-of-" + s.Name}, nil
}

func (f *fakeScaleSets) GetRunnerByName(_ context.Context, name string) (*scaleset.RunnerReference, error) {
	f.lookups++
	if f.failWith != nil {
		return nil, f.failWith
	}
	id, ok := f.runners[name]
	if !ok {
		return nil, nil
	}
	return &scaleset.RunnerReference{ID: id, Name: name}, nil
}

func (f *fakeScaleSets) RemoveRunner(_ context.Context, id int64) error {
	if f.working[int(id)] {
		return fmt.Errorf("DELETE runner %d: %w: still running", id, scaleset.JobStillRunningError)
	}
	f.removed = append(f.removed, id)
	return nil
}

const githubHostJSON = `{"name":"build-1","classes":[
 {"name":"check","repo":"https://github.com/example-org/app","labels":["self-hosted","check"],"weight":1,"priority":6,"runner":{"image":"i","command":["/run.sh"]}}]}`

func testGitHub(t *testing.T, hostJSON string) (*github, *fakeScaleSets, *config.Host) {
	t.Helper()
	host, err := config.Parse([]byte(hostJSON))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeScaleSets{groups: map[string]int{}, sets: map[string]*scaleset.RunnerScaleSet{}, nextID: 40,
		runners: map[string]int{}, working: map[int]bool{}}
	g := newGitHub(host, &signIn{token: "token"})
	g.connect = func(repo string) (scaleSets, error) {
		if repo != "https://github.com/example-org/app" {
			t.Fatalf("client for %s", repo)
		}
		return fake, nil
	}
	return g, fake, host
}

func TestScaleSetIsCreatedOncePerClassAndMachineAndUpdatedAfterwards(t *testing.T) {
	g, fake, host := testGitHub(t, githubHostJSON)
	ctx := context.Background()
	client, _ := g.client(host.Classes[0].Repo)
	id, err := g.ensureScaleSet(ctx, client, host.Classes[0])
	if err != nil {
		t.Fatal(err)
	}
	set := fake.sets["check-build-1"]
	if set == nil || set.ID != id || set.RunnerGroupID != 1 || !set.RunnerSetting.DisableUpdate {
		t.Fatalf("created %+v with id %d", set, id)
	}
	if got := []string{set.Labels[0].Name, set.Labels[1].Name}; !slices.Equal(got, []string{"self-hosted", "check"}) {
		t.Fatalf("labels %v", got)
	}
	// A second start with other labels updates the same scale set instead of creating another.
	cl := host.Classes[0]
	cl.Labels = []string{"check"}
	again, err := g.ensureScaleSet(ctx, client, cl)
	if err != nil || again != id || len(fake.sets) != 1 || len(fake.sets["check-build-1"].Labels) != 1 {
		t.Fatalf("second start: id %d (was %d), sets %v, %v", again, id, fake.sets, err)
	}
}

func TestScaleSetGoesIntoTheConfiguredRunnerGroup(t *testing.T) {
	g, fake, host := testGitHub(t, `{"name":"build-1","runnerGroup":"ci","classes":[
 {"name":"check","repo":"https://github.com/example-org/app","labels":["check"],"weight":1,"priority":6,"runner":{"image":"i","command":["/run.sh"]}}]}`)
	client, _ := g.client(host.Classes[0].Repo)
	if _, err := g.ensureScaleSet(context.Background(), client, host.Classes[0]); err == nil {
		t.Fatal("a runner group GitHub does not know was accepted")
	}
	fake.groups["ci"] = 7
	if _, err := g.ensureScaleSet(context.Background(), client, host.Classes[0]); err != nil || fake.sets["check-build-1"].RunnerGroupID != 7 {
		t.Fatalf("%+v, %v", fake.sets["check-build-1"], err)
	}
}

func TestJitRegistersTheRunnerInTheScaleSetOfItsClass(t *testing.T) {
	g, fake, host := testGitHub(t, githubHostJSON)
	ctx := context.Background()
	if _, err := g.jit(ctx, "check", "check-build-1-ab12"); err == nil {
		t.Fatal("a runner was registered before the scale set exists")
	}
	client, _ := g.client(host.Classes[0].Repo)
	id, _ := g.ensureScaleSet(ctx, client, host.Classes[0])
	cfg, err := g.jit(ctx, "check", "check-build-1-ab12")
	if err != nil || cfg != "jit-of-check-build-1-ab12" || !slices.Equal(fake.jit, []string{fmt.Sprintf("check-build-1-ab12@%d", id)}) {
		t.Fatalf("jit %q, %v, calls %v", cfg, err, fake.jit)
	}
	if _, err := g.jit(ctx, "nope", "x"); err == nil {
		t.Fatal("unknown class accepted")
	}
}

func TestReleaseTellsARunnerWithAJobFromAnIdleOne(t *testing.T) {
	g, fake, _ := testGitHub(t, githubHostJSON)
	ctx := context.Background()
	fake.runners = map[string]int{"idle": 11, "working": 12}
	fake.working[12] = true

	if busy, err := g.release(ctx, "check", "idle"); busy || err != nil || !slices.Equal(fake.removed, []int64{11}) {
		t.Fatalf("idle runner: busy %v, %v, removed %v", busy, err, fake.removed)
	}
	if busy, err := g.release(ctx, "check", "working"); !busy || err != nil || len(fake.removed) != 1 {
		t.Fatalf("working runner: busy %v, %v, removed %v", busy, err, fake.removed)
	}
	// A runner GitHub no longer knows has no job: nothing to take back.
	if busy, err := g.release(ctx, "check", "gone"); busy || err != nil || len(fake.removed) != 1 {
		t.Fatalf("unknown runner: busy %v, %v", busy, err)
	}
	// When GitHub does not answer, nobody knows: the caller must keep the runner.
	fake.failWith = errors.New("GitHub is down")
	if _, err := g.release(ctx, "check", "idle"); err == nil {
		t.Fatal("no error although GitHub did not answer")
	}
	if _, err := g.release(ctx, "nope", "idle"); err == nil {
		t.Fatal("unknown class accepted")
	}
}

func TestConnectReasonNamesTheCauseWithoutDetails(t *testing.T) {
	detail := "request GET https://pipelines.example/secret-path failed"
	for want, err := range map[string]error{
		"GitHub rejected the token (expired, revoked or wrong)":                       fmt.Errorf("session: %w: %s", scaleset.UnauthorizedError, detail),
		"repository or runner group not found (or the token cannot see it)":           fmt.Errorf("scale set: %w: %s", scaleset.NotFoundError, detail),
		"another scheduler holds this scale set's session (same machine name twice?)": fmt.Errorf("session: %w: %s", scaleset.ConflictError, detail),
		"GitHub rate limit": fmt.Errorf("session: %w", &scaleset.RateLimitError{StatusCode: 429}),
		"GitHub refused the token (missing permission: Administration read and write)": errors.New(detail + `(status="403 Forbidden")`),
		"GitHub not reachable":                 fmt.Errorf("session: %w", &net.DNSError{Err: "no such host", Name: "api.github.com"}),
		"error, see the scheduler's log":       errors.New(detail),
		"GitHub's long poll stopped answering": errStalled,
		"the session ended":                    nil,
	} {
		if got := connectReason(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}

func TestNoRunnerForAPublicRepositoryUnlessTheClassAllowsIt(t *testing.T) {
	g, fake, host := testGitHub(t, githubHostJSON)
	ctx := context.Background()
	g.visible = newVisibility(&http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return answer(http.StatusOK, `{"private":false,"visibility":"public"}`), nil
	})})
	client, _ := g.client(host.Classes[0].Repo)
	if _, err := g.ensureScaleSet(ctx, client, host.Classes[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := g.jit(ctx, "check", "check-build-1-ab12"); err == nil || !strings.Contains(err.Error(), "public repository") {
		t.Fatalf("a runner of a public repository was registered: %v", err)
	}
	if len(fake.jit) != 0 {
		t.Fatalf("GitHub was asked for a runner: %v", fake.jit)
	}
	host.Classes[0].AllowPublicRepository = true
	if _, err := g.jit(ctx, "check", "check-build-1-ab12"); err != nil {
		t.Fatalf("allowed class refused: %v", err)
	}
}
