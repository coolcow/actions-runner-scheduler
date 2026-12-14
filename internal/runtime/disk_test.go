package runtime

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseImagesLeavesOutWhatContainersUse(t *testing.T) {
	out := "sha256:aaa\trunner\tlocal\t2026-12-01 10:00:00 +0100 CET\n" +
		"sha256:bbb\tghcr.io/org/tool\t1.2\t2026-11-01 10:00:00 +0000 UTC\n" +
		"sha256:ccc\t<none>\t<none>\t2026-10-01 10:00:00 +0000 UTC\n" +
		"sha256:ddd\tnode\tlatest\t2026-10-02 10:00:00 +0000 UTC\n" +
		"sha256:eee\tby-id\tv1\t2026-10-03 10:00:00 +0000 UTC\n"
	got := ParseImages(out, map[string]bool{"runner:local": true, "node": true, "sha256:eee": true})
	if len(got) != 2 {
		t.Fatalf("images %+v", got)
	}
	if got[0].Ref != "ghcr.io/org/tool:1.2" || got[0].Repository != "ghcr.io/org/tool" || got[0].Created.Month() != time.November {
		t.Errorf("tagged image %+v", got[0])
	}
	if got[1].Ref != "sha256:ccc" || got[1].Repository != "" {
		t.Errorf("untagged image %+v", got[1])
	}
}

func TestOldContainersOnlyBeforeTheCut(t *testing.T) {
	cut := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	out := "old\t2026-12-14 09:00:00 +0000 UTC\nnew\t2026-12-14 10:30:00 +0000 UTC\nodd\tyesterday\n"
	if got := oldContainers(out, cut); !slices.Equal(got, []string{"old"}) {
		t.Fatalf("got %v", got)
	}
}

func TestRemoveLeftoversTouchesOnlyStoppedContainersOfTheScheduler(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$1 $*" in
ps*label=arsch.class*) printf 'check-build-1-ab\t2020-01-01 00:00:00 +0000 UTC\n' ;;
esac`)
	if err := d.RemoveLeftovers(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(calls(), "\n")
	for _, want := range []string{"status=exited", "rm -v check-build-1-ab", "image prune -f", "builder prune -f --filter until=24h"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	for _, c := range calls() {
		if strings.HasPrefix(c, "ps") && !strings.Contains(c, "label=") {
			t.Errorf("listed containers without the scheduler's label: %s", c)
		}
		if strings.Contains(c, "volume") || strings.Contains(c, " -f -v") || strings.Contains(c, "prune -af") {
			t.Errorf("went too far: %s", c)
		}
	}
}

func TestUnusedImagesAsksDockerWhichImagesContainersUse(t *testing.T) {
	d, _, _ := fakeDocker(t, `case "$1" in
image) printf 'sha256:aaa\trunner\tlocal\t2026-12-01 10:00:00 +0000 UTC\nsha256:bbb\told\t1\t2026-11-01 10:00:00 +0000 UTC\n' ;;
ps) printf 'c1\trunner:local\nc2\tsomething\n' ;;
inspect) printf 'sha256:zzz\nsha256:bbb\n' ;;
esac`)
	got, err := d.UnusedImages(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("images %+v, err %v", got, err)
	}
}
