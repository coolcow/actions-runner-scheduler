package central

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/override"
)

func TestTheCoordinatorKeepsTheOverridesAndRefusesLostUpdates(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, f := context.Background(), s.Overrides()
	raw, v, err := f.Get(ctx)
	if raw != nil || v != "" || err != nil {
		t.Fatalf("no file yet: %q %q %v", raw, v, err)
	}
	until := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	one := override.File{Overrides: []override.Override{{ID: "laptop-off", Hosts: []string{"laptop"}, Pause: true,
		Until: until, By: "ana", Why: "needs the laptop"}}}
	if err := f.Put(ctx, one.Marshal(), "", "prio: set laptop-off\n\nneeds the laptop (ana)"); err != nil {
		t.Fatal(err)
	}
	raw, v, err = f.Get(ctx)
	if err != nil || v == "" || !strings.Contains(string(raw), `"laptop-off"`) {
		t.Fatalf("after set: %q %q %v", raw, v, err)
	}
	// A change over an older version is refused, so two writers cannot lose each other's change.
	if err := f.Put(ctx, override.File{}.Marshal(), "", "prio: clear laptop-off"); !errors.Is(err, override.ErrConflict) {
		t.Fatalf("stale write: %v", err)
	}
	if err := f.Put(ctx, []byte(`{"overrides": 1}`), v, "x"); err == nil {
		t.Fatal("a broken file kept")
	}
	if err := f.Put(ctx, override.File{}.Marshal(), v, "prio: clear laptop-off\n\n(API client page)"); err != nil {
		t.Fatal(err)
	}
	if raw, _, _ := f.Get(ctx); strings.Contains(string(raw), "laptop-off") {
		t.Fatalf("still there: %s", raw)
	}
	// The version before stays in the history, with who replaced it.
	versions, err := s.versions(s.Dir + "/history/overrides")
	if err != nil || len(versions) != 1 {
		t.Fatalf("history: %v %v", versions, err)
	}
}
