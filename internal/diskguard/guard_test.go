package diskguard

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"
)

const gB = int64(1e9)

// fakeDocker frees space on a fake disk: each step gives what the test set.
type fakeDocker struct {
	free                  *int64
	leftovers, buildCache int64
	images                []Image
	imageSize             map[string]int64
	inUse                 map[string]bool
	calls                 []string
}

func (f *fakeDocker) RemoveLeftovers(context.Context) error {
	f.calls = append(f.calls, StepLeftovers)
	*f.free += f.leftovers
	return nil
}

func (f *fakeDocker) PruneBuildCache(context.Context) error {
	f.calls = append(f.calls, StepBuildCache)
	*f.free += f.buildCache
	return nil
}

func (f *fakeDocker) UnusedImages(context.Context) ([]Image, error) { return f.images, nil }

func (f *fakeDocker) RemoveImage(_ context.Context, ref string) error {
	if f.inUse[ref] {
		return errors.New("conflict")
	}
	f.calls = append(f.calls, "rm "+ref)
	*f.free += f.imageSize[ref]
	return nil
}

func newGuard(free *int64, d *fakeDocker) *Guard {
	d.free = free
	return &Guard{
		Path:       "/var/lib/arsch",
		MinFree:    func(total int64) int64 { return total / 10 },
		TargetFree: func(total int64) int64 { return total / 5 },
		Disk:       func() (int64, int64, error) { return *free, 100 * gB, nil },
		Docker:     d,
		Cooldown:   10 * time.Minute,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestNothingToDoAboveTheMinimum(t *testing.T) {
	free := 11 * gB
	d := &fakeDocker{leftovers: gB}
	g := newGuard(&free, d)
	if c := g.Check(context.Background()); c != nil || len(d.calls) > 0 {
		t.Fatalf("cleaned up with 11 of 100 GB free: %+v %v", c, d.calls)
	}
	st := g.Stats()
	if st.FreeBytes != 11*gB || st.MinFreeBytes != 10*gB || st.TargetFreeBytes != 20*gB || st.Cleanups != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestStopsAtTheFirstStepThatReachesTheTarget(t *testing.T) {
	free := 5 * gB
	d := &fakeDocker{leftovers: 16 * gB, buildCache: 10 * gB}
	g := newGuard(&free, d)
	c := g.Check(context.Background())
	if c == nil || !c.Reached || c.FreeAfter != 21*gB || len(c.Steps) != 1 || c.Steps[0].FreedBytes != 16*gB {
		t.Fatalf("cleanup %+v", c)
	}
	if !slices.Equal(d.calls, []string{StepLeftovers}) {
		t.Fatalf("went further than needed: %v", d.calls)
	}
}

func TestImagesOldestFirstKeepsClassImagesAndStopsAtTheTarget(t *testing.T) {
	free := 5 * gB
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	d := &fakeDocker{leftovers: gB, buildCache: gB,
		images: []Image{
			{Ref: "new:1", Repository: "new", Created: day.Add(72 * time.Hour)},
			{Ref: "runner-image:local", Repository: "runner-image", Created: day},
			{Ref: "old:1", Repository: "old", Created: day.Add(time.Hour)},
			{Ref: "kept:1", Repository: "kept", Created: day.Add(2 * time.Hour)},
			{Ref: "busy:1", Repository: "busy", Created: day.Add(3 * time.Hour)},
			{Ref: "mid:1", Repository: "mid", Created: day.Add(24 * time.Hour)},
		},
		imageSize: map[string]int64{"old:1": 7 * gB, "mid:1": 7 * gB, "new:1": 7 * gB, "runner-image:local": 50 * gB, "kept:1": 50 * gB},
		inUse:     map[string]bool{"busy:1": true},
	}
	g := newGuard(&free, d)
	g.Keep = []string{"runner-image:local", "docker.io/library/kept"}
	c := g.Check(context.Background())
	want := []string{StepLeftovers, StepBuildCache, "rm old:1", "rm mid:1"}
	if !slices.Equal(d.calls, want) {
		t.Fatalf("calls %v, want %v", d.calls, want)
	}
	if !c.Reached || c.FreeAfter != 21*gB || c.Steps[2].Removed != 2 || c.Steps[2].Error == "" {
		t.Fatalf("cleanup %+v", c)
	}
}

func TestActionsCacheLastAndOnlyWhatIsMissing(t *testing.T) {
	free := 5 * gB
	d := &fakeDocker{leftovers: gB}
	g := newGuard(&free, d)
	var asked int64
	g.Cache = func(n int64) int64 {
		asked = n
		free += n
		return n
	}
	c := g.Check(context.Background())
	if asked != 14*gB || !c.Reached || c.Steps[len(c.Steps)-1].Name != StepActionsCache {
		t.Fatalf("asked the cache for %d, cleanup %+v", asked, c)
	}
}

func TestWaitsAfterAShortCleanupUnlessTheDiskFillsFurther(t *testing.T) {
	free := 5 * gB
	d := &fakeDocker{leftovers: gB}
	g := newGuard(&free, d)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	g.Now = func() time.Time { return now }
	if c := g.Check(context.Background()); c == nil || c.Reached {
		t.Fatalf("first cleanup %+v", c)
	}
	now = now.Add(time.Minute)
	if c := g.Check(context.Background()); c != nil {
		t.Fatal("cleaned up again within the cooldown")
	}
	free -= 2 * gB
	if c := g.Check(context.Background()); c == nil {
		t.Fatal("no cleanup though the disk filled further")
	}
	now = now.Add(20 * time.Minute)
	if c := g.Check(context.Background()); c == nil {
		t.Fatal("no cleanup after the cooldown")
	}
	if st := g.Stats(); st.Cleanups != 3 || st.FreedBytes != 3*gB {
		t.Fatalf("stats %+v", st)
	}
}

func TestDiskNotMeasured(t *testing.T) {
	g := newGuard(new(int64), &fakeDocker{})
	g.Disk = func() (int64, int64, error) { return 0, 0, errors.New("no such file") }
	if g.Check(context.Background()) != nil || g.Stats().Error == "" {
		t.Fatal("a disk that cannot be measured must not be cleaned up, and must show why")
	}
}

func TestRepository(t *testing.T) {
	for in, want := range map[string]string{
		"docker:29-dind":                     "docker",
		"docker.io/library/docker":           "docker",
		"ghcr.io/org/img:1.2@sha256:abc":     "ghcr.io/org/img",
		"registry.example:5000/team/img":     "registry.example:5000/team/img",
		"registry.example:5000/team/img:tag": "registry.example:5000/team/img",
		"myoung34/github-runner:latest":      "myoung34/github-runner",
	} {
		if got := Repository(in); got != want {
			t.Errorf("Repository(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatches(t *testing.T) {
	for _, c := range []struct {
		pattern, ref string
		want         bool
	}{
		{"*:local", "my-runner:local", true},
		{"*:local", "registry.example:5000/team/img:local", true},
		{"*:local", "my-runner:localx", false},
		{"ghcr.io/example-org/*", "ghcr.io/example-org/tool:1", true},
		{"ghcr.io/example-org/*", "ghcr.io/other/tool:1", false},
		{"*tool*", "ghcr.io/example-org/tool:1", true},
		{"a*b*c", "abc", true},
		{"a*b*c", "acb", false},
	} {
		if got := Matches(c.pattern, c.ref); got != c.want {
			t.Errorf("Matches(%q, %q) = %v", c.pattern, c.ref, got)
		}
	}
}

func TestKeepPatternsKeepLocalBuilds(t *testing.T) {
	free := 5 * gB
	d := &fakeDocker{images: []Image{
		{Ref: "tool:local", Repository: "tool"}, {Ref: "old:1", Repository: "old"},
	}, imageSize: map[string]int64{"tool:local": 50 * gB, "old:1": gB}}
	g := newGuard(&free, d)
	g.Keep = []string{"*:local"}
	g.Check(context.Background())
	if slices.Contains(d.calls, "rm tool:local") || !slices.Contains(d.calls, "rm old:1") {
		t.Fatalf("calls %v", d.calls)
	}
}
