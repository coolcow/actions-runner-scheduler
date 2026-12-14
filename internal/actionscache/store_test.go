package actionscache

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testStore is a store with a clock and a disk the test controls.
type testStore struct {
	*Store
	now  time.Time
	free int64
}

func newTestStore(t *testing.T, l Limits) *testStore {
	t.Helper()
	return openTestStore(t, t.TempDir(), l)
}

func openTestStore(t *testing.T, dir string, l Limits) *testStore {
	t.Helper()
	s, err := Open(dir, l)
	if err != nil {
		t.Fatal(err)
	}
	ts := &testStore{Store: s, now: t0, free: 1 << 40}
	s.Now = func() time.Time { return ts.now }
	s.Free = func() (int64, error) { return ts.free, nil }
	return ts
}

func job(repo, ref string) Principal {
	return Principal{Repo: repo, Grants: []Grant{{Scope: ref, Permission: 3}, {Scope: "refs/heads/main", Permission: 1}}}
}

var mainJob = Principal{Repo: "1", Grants: []Grant{{Scope: "refs/heads/main", Permission: 3}}}

// save stores data under key in one piece.
func (ts *testStore) save(t *testing.T, p Principal, key string, data string) Entry {
	t.Helper()
	id, err := ts.Reserve(p, key, "v1")
	if err != nil {
		t.Fatalf("reserve %s: %v", key, err)
	}
	if err := ts.WriteBlock(id, "", strings.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
	e, err := ts.Finalize(p, key, "v1", int64(len(data)))
	if err != nil {
		t.Fatalf("finalize %s: %v", key, err)
	}
	ts.now = ts.now.Add(time.Minute)
	return e
}

func (ts *testStore) read(t *testing.T, id int64) string {
	t.Helper()
	a, _, err := ts.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	raw, err := io.ReadAll(io.NewSectionReader(a, 0, a.Size()))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestBlocksAreJoinedInTheCommittedOrder(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	id, err := ts.Reserve(mainJob, "k", "v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct{ id, data string }{{"b2", "world"}, {"b1", "hello "}, {"x", "dropped"}, {"b2", "World"}} {
		if err := ts.WriteBlock(id, b.id, strings.NewReader(b.data), int64(len(b.data))); err != nil {
			t.Fatal(err)
		}
	}
	if err := ts.Commit(id, []string{"b1", "b2"}); err != nil {
		t.Fatal(err)
	}
	e, err := ts.Finalize(mainJob, "k", "v1", 11)
	if err != nil {
		t.Fatal(err)
	}
	if got := ts.read(t, e.ID); got != "hello World" {
		t.Fatalf("archive %q", got)
	}
	if st := ts.Stats(); st.UsedBytes != 11 || st.Entries != 1 || st.Saves != 1 {
		t.Fatalf("stats %+v: the dropped block must not count", st)
	}
}

func TestFinalizeChecksTheUpload(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	id, _ := ts.Reserve(mainJob, "k", "v1")
	_ = ts.WriteBlock(id, "a", strings.NewReader("abc"), 3)
	if _, err := ts.Finalize(mainJob, "k", "v1", 3); !errors.Is(err, ErrState) {
		t.Fatalf("finalize before commit: %v", err)
	}
	id, _ = ts.Reserve(mainJob, "k", "v1")
	_ = ts.WriteBlock(id, "", strings.NewReader("abc"), 3)
	if _, err := ts.Finalize(mainJob, "k", "v1", 4); !errors.Is(err, ErrState) {
		t.Fatalf("finalize with the wrong size: %v", err)
	}
	// A short body is no block.
	id, _ = ts.Reserve(mainJob, "k", "v1")
	if err := ts.WriteBlock(id, "", strings.NewReader("ab"), 3); err == nil {
		t.Fatal("short body taken")
	}
}

func TestOneEntryPerKeyVersionAndScope(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	ts.save(t, mainJob, "k", "a")
	if _, err := ts.Reserve(mainJob, "k", "v1"); !errors.Is(err, ErrExists) {
		t.Fatalf("second save of the same key: %v", err)
	}
	if _, err := ts.Reserve(mainJob, "k", "v2"); err != nil {
		t.Fatalf("another version: %v", err)
	}
	if _, err := ts.Reserve(mainJob, "k", "v2"); !errors.Is(err, ErrExists) {
		t.Fatalf("a save in progress: %v", err)
	}
	ts.now = ts.now.Add(uploadIdle)
	if _, err := ts.Reserve(mainJob, "k", "v2"); err != nil {
		t.Fatalf("a stalled save must give way: %v", err)
	}
	readOnly := Principal{Repo: "1", Grants: []Grant{{Scope: "refs/heads/main", Permission: 1}}}
	if _, err := ts.Reserve(readOnly, "other", "v1"); !errors.Is(err, ErrScope) {
		t.Fatalf("save without a writable scope: %v", err)
	}
}

func TestLookupFollowsGitHubsRules(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	ts.save(t, mainJob, "deps-linux-aaa", "main old")
	ts.save(t, mainJob, "deps-linux-bbb", "main new")
	feature := job("1", "refs/heads/feature")
	ts.save(t, feature, "deps-linux-ccc", "feature")
	ts.save(t, job("2", "refs/heads/main"), "deps-linux-zzz", "other repo")

	look := func(p Principal, key string, restore ...string) string {
		e, ok := ts.Lookup(p, key, restore, "v1")
		if !ok {
			return ""
		}
		return ts.read(t, e.ID)
	}
	if got := look(mainJob, "deps-linux-aaa"); got != "main old" {
		t.Errorf("exact key: %q", got)
	}
	if got := look(mainJob, "deps-linux-xxx", "deps-linux-"); got != "main new" {
		t.Errorf("restore key takes the newest: %q", got)
	}
	if got := look(feature, "deps-linux-xxx", "deps-linux-"); got != "feature" {
		t.Errorf("the job's own branch comes first: %q", got)
	}
	if got := look(feature, "deps-linux-aaa"); got != "main old" {
		t.Errorf("a branch reads main: %q", got)
	}
	if got := look(mainJob, "deps-linux-ccc"); got != "" {
		t.Errorf("main must not read a branch's cache: %q", got)
	}
	if got := look(job("3", "refs/heads/main"), "deps-linux-zzz", "deps-"); got != "" {
		t.Errorf("another repository's cache: %q", got)
	}
	if _, ok := ts.Lookup(mainJob, "deps-linux-aaa", nil, "v2"); ok {
		t.Error("another version matched")
	}
	if st := ts.Stats(); st.Hits != 4 || st.Misses != 3 || st.Repositories != 2 {
		t.Errorf("stats %+v", st)
	}
}

func TestTheLimitEvictsTheLeastRecentlyUsed(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 10})
	a := ts.save(t, mainJob, "a", "aaaa")
	b := ts.save(t, mainJob, "b", "bbbb")
	ts.Lookup(mainJob, "a", nil, "v1") // a is now used more recently than b
	ts.now = ts.now.Add(time.Minute)
	ts.save(t, mainJob, "c", "cccc")
	if _, _, err := ts.Open(b.ID); err == nil {
		t.Error("b, the least recently used, should be gone")
	}
	if _, _, err := ts.Open(a.ID); err != nil {
		t.Error("a was used and should stay")
	}
	if st := ts.Stats(); st.UsedBytes > 10 || st.Evictions != 1 {
		t.Errorf("stats %+v", st)
	}
	// Bigger than the whole cache: refused, nothing removed.
	id, _ := ts.Reserve(mainJob, "huge", "v1")
	if err := ts.WriteBlock(id, "", strings.NewReader(strings.Repeat("x", 11)), 11); !errors.Is(err, ErrFull) {
		t.Fatalf("an archive above the limit: %v", err)
	}
	if st := ts.Stats(); st.Entries != 2 || st.Refused != 1 {
		t.Errorf("stats %+v", st)
	}
}

func TestTheCacheLeavesTheDiskItsFreeSpace(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20, MinFreeBytes: 100})
	ts.free = 110
	ts.save(t, mainJob, "a", "aaaaa")
	ts.free -= 5
	// 105 free: a second archive of 10 would leave 95. The old one makes room.
	ts.save(t, mainJob, "b", "bbbbbbbbbb")
	if st := ts.Stats(); st.Entries != 1 || st.Evictions != 1 {
		t.Fatalf("stats %+v", st)
	}
	// The disk fills for other reasons: the sweep gives way.
	ts.free = 50
	if err := ts.Sweep(); err != nil {
		t.Fatal(err)
	}
	if st := ts.Stats(); st.Entries != 0 {
		t.Fatalf("stats %+v: the cache must give way to a full disk", st)
	}
	id, _ := ts.Reserve(mainJob, "c", "v1")
	if err := ts.WriteBlock(id, "", strings.NewReader("c"), 1); !errors.Is(err, ErrFull) {
		t.Fatalf("a save on a full disk: %v", err)
	}
}

func TestSweepRemovesOldEntriesAndStalledUploads(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20, MaxAge: 48 * time.Hour})
	old := ts.save(t, mainJob, "old", "o")
	used := ts.save(t, mainJob, "used", "u")
	id, _ := ts.Reserve(mainJob, "stalled", "v1")
	_ = ts.WriteBlock(id, "b", strings.NewReader("s"), 1)
	ts.now = ts.now.Add(47 * time.Hour)
	ts.Lookup(mainJob, "used", nil, "v1")
	ts.now = ts.now.Add(2 * time.Hour)
	if err := ts.Sweep(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.Open(old.ID); err == nil {
		t.Error("an entry nobody restored for 49 hours should be gone")
	}
	if _, _, err := ts.Open(used.ID); err != nil {
		t.Error("an entry restored 2 hours ago should stay")
	}
	if _, err := os.Stat(ts.uploadDir(id)); !os.IsNotExist(err) {
		t.Error("the stalled upload should be gone")
	}
}

func TestTheIndexSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	ts := openTestStore(t, dir, Limits{MaxBytes: 1 << 20})
	e := ts.save(t, mainJob, "k", "kept")
	id, _ := ts.Reserve(mainJob, "half", "v1")
	_ = ts.WriteBlock(id, "b", strings.NewReader("x"), 1)
	_ = os.MkdirAll(filepath.Join(dir, "entries", "999"), 0o700) // a leftover without entry

	ts2 := openTestStore(t, dir, Limits{MaxBytes: 1 << 20})
	if got := ts2.read(t, e.ID); got != "kept" {
		t.Fatalf("after restart: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "entries", "999")); !os.IsNotExist(err) {
		t.Error("a leftover directory should be removed")
	}
	if st := ts2.Stats(); st.UsedBytes != 4 {
		t.Errorf("stats %+v: the upload in progress is dropped on restart", st)
	}
}

func TestArchiveReadsAcrossParts(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	id, _ := ts.Reserve(mainJob, "k", "v1")
	parts := []string{"0123", "4567", "89"}
	var names []string
	for i, p := range parts {
		n := string(rune('a' + i))
		names = append(names, n)
		_ = ts.WriteBlock(id, n, strings.NewReader(p), int64(len(p)))
	}
	_ = ts.Commit(id, names)
	e, err := ts.Finalize(mainJob, "k", "v1", 10)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := ts.Open(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	buf := make([]byte, 6)
	n, err := a.ReadAt(buf, 2)
	if n != 6 || err != nil || !bytes.Equal(buf, []byte("234567")) {
		t.Fatalf("ReadAt(2) = %d %v %q", n, err, buf[:n])
	}
	n, err = a.ReadAt(buf, 7)
	if n != 3 || err != io.EOF || string(buf[:n]) != "789" {
		t.Fatalf("ReadAt(7) = %d %v %q", n, err, buf[:n])
	}
}

func TestNoCommitWhileABlockIsWritten(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	id, _ := ts.Reserve(mainJob, "k", "v1")
	_ = ts.WriteBlock(id, "a", strings.NewReader("aa"), 2)
	pr, pw := io.Pipe()
	done := make(chan error)
	go func() { done <- ts.WriteBlock(id, "b", pr, 4) }()
	_, _ = pw.Write([]byte("bb")) // the block is on its way
	if err := ts.Commit(id, []string{"a"}); !errors.Is(err, ErrState) {
		t.Fatalf("commit while a block is written: %v", err)
	}
	_, _ = pw.Write([]byte("bb"))
	_ = pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := ts.Commit(id, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	// Room promised to blocks on their way counts against the free disk too.
	ts2 := newTestStore(t, Limits{MaxBytes: 1 << 20, MinFreeBytes: 100})
	ts2.free = 110
	id2, _ := ts2.Reserve(mainJob, "x", "v1")
	pr2, pw2 := io.Pipe()
	go func() { done <- ts2.WriteBlock(id2, "a", pr2, 8) }()
	_, _ = pw2.Write([]byte("1"))
	if err := ts2.WriteBlock(id2, "b", strings.NewReader("12345678"), 8); !errors.Is(err, ErrFull) {
		t.Fatalf("two blocks of 8 with 10 to spare: %v", err)
	}
	_, _ = pw2.Write([]byte("2345678"))
	_ = pw2.Close()
	<-done
}

func TestShrinkGivesUpTheLeastRecentlyUsedFirst(t *testing.T) {
	ts := newTestStore(t, Limits{MaxBytes: 1 << 20})
	a := ts.save(t, mainJob, "a", "aaaa")
	b := ts.save(t, mainJob, "b", "bbbb")
	c := ts.save(t, mainJob, "c", "cccc")
	if _, ok := ts.Lookup(mainJob, "a", nil, "v1"); !ok {
		t.Fatal("a not found")
	}
	if freed := ts.Shrink(5); freed != 8 {
		t.Fatalf("freed %d, want 8 (b and c, a was just used)", freed)
	}
	for _, e := range []Entry{b, c} {
		if _, _, err := ts.Open(e.ID); err == nil {
			t.Errorf("%s still there", e.Key)
		}
	}
	if ts.read(t, a.ID) != "aaaa" {
		t.Error("a went")
	}
	if freed := ts.Shrink(100); freed != 4 || ts.Stats().Entries != 0 {
		t.Fatalf("freed %d, entries %d", freed, ts.Stats().Entries)
	}
}
