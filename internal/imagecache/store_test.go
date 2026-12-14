package imagecache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func testStore(t *testing.T, l Limits) (*Store, *time.Time, *int64) {
	t.Helper()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	free := int64(1 << 40)
	s, err := Open(t.TempDir(), l)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return now }
	s.Free = func() (int64, error) { return free, nil }
	return s, &now, &free
}

func put(t *testing.T, s *Store, content string) string {
	t.Helper()
	d := digestOf([]byte(content))
	if err := s.Put(d, "", []byte(content)); err != nil {
		t.Fatalf("put %q: %v", content, err)
	}
	return d
}

func TestTheStoreKeepsContentOnlyUnderItsDigest(t *testing.T) {
	s, _, _ := testStore(t, Limits{MaxBytes: 1000})
	d := put(t, s, "layer one")
	f, it, ok := s.Get(d, true)
	if !ok || it.Size != 9 {
		t.Fatalf("get: %v %+v", ok, it)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "layer one" {
		t.Fatalf("content %q", b)
	}
	if err := s.Put(digestOf([]byte("other")), "", []byte("forged")); !errors.Is(err, ErrDigest) {
		t.Fatalf("wrong digest: %v", err)
	}
	w, _ := s.Begin(10)
	_, _ = w.Write([]byte("short"))
	if err := w.Commit(digestOf([]byte("short")), ""); !errors.Is(err, ErrDigest) {
		t.Fatalf("incomplete: %v", err)
	}
	if st := s.Stats(); st.Items != 1 || st.UsedBytes != 9 || st.Hits != 1 || st.Saves != 1 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestTheStoreNeverGrowsPastItsLimit(t *testing.T) {
	s, now, _ := testStore(t, Limits{MaxBytes: 25})
	a := put(t, s, "aaaaaaaaaa")
	*now = now.Add(time.Minute)
	b := put(t, s, "bbbbbbbbbb")
	*now = now.Add(time.Minute)
	f, _, _ := s.Get(a, true) // a is now the more recently used
	f.Close()
	*now = now.Add(time.Minute)
	put(t, s, "cccccccccc")
	if _, ok := s.Has(b); ok {
		t.Fatal("the least recently used must go")
	}
	if _, ok := s.Has(a); !ok {
		t.Fatal("the recently used must stay")
	}
	if st := s.Stats(); st.UsedBytes > 25 || st.Evictions != 1 {
		t.Fatalf("stats: %+v", st)
	}
	if _, err := s.Begin(26); !errors.Is(err, ErrFull) {
		t.Fatalf("larger than the limit: %v", err)
	}
	// A download in progress counts.
	w, err := s.Begin(20)
	if err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.UsedBytes > 25 {
		t.Fatalf("pending counted: %+v", st)
	}
	w.Abort()
}

func TestTheStoreLeavesTheDiskItsFreeSpace(t *testing.T) {
	s, _, free := testStore(t, Limits{MaxBytes: 1000, MinFreeBytes: 100})
	a := put(t, s, "aaaaaaaaaa")
	*free = 105 // 10 more would leave 95; the disk filled up for other reasons
	if _, err := s.Begin(10); !errors.Is(err, ErrFull) {
		t.Fatalf("no room on the disk: %v", err)
	}
	if _, ok := s.Has(a); ok {
		t.Fatal("the cache must give way to the disk's free space")
	}
	*free = 500
	if _, err := s.Begin(10); err != nil {
		t.Fatalf("room again: %v", err)
	}
	b := put(t, s, "bbbbbbbbbb")
	*free = 50
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Has(b); ok {
		t.Fatal("the sweep must give way to the disk's free space too")
	}
}

func TestTheStoreForgetsWhatNobodyPulled(t *testing.T) {
	s, now, _ := testStore(t, Limits{MaxBytes: 1000, MaxAge: 14 * 24 * time.Hour})
	old := put(t, s, "old layer")
	s.Tag("library/alpine", "3", old)
	*now = now.Add(10 * 24 * time.Hour)
	fresh := put(t, s, "fresh layer")
	*now = now.Add(5 * 24 * time.Hour)
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Has(old); ok {
		t.Fatal("15 days unused must go")
	}
	if _, ok := s.Has(fresh); !ok {
		t.Fatal("5 days unused must stay")
	}
	if _, ok := s.Resolve("library/alpine", "3"); ok {
		t.Fatal("the tag of a removed manifest must go")
	}
}

func TestTheStoreSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Limits{MaxBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	d := put(t, s, "kept")
	s.Tag("library/alpine", "latest", d)
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	// Leftovers of a crash: a download and a file the index does not know.
	_ = os.WriteFile(filepath.Join(dir, "tmp", "dl-1"), []byte("half"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "blobs", "deadbeef"), []byte("stray"), 0o600)
	s2, err := Open(dir, Limits{MaxBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s2.Resolve("library/alpine", "latest"); !ok || got != d {
		t.Fatalf("tag after restart: %v %v", got, ok)
	}
	if st := s2.Stats(); st.Items != 1 || st.UsedBytes != 4 {
		t.Fatalf("stats after restart: %+v", st)
	}
	for _, p := range []string{"tmp/dl-1", "blobs/deadbeef"} {
		if _, err := os.Stat(filepath.Join(dir, p)); !os.IsNotExist(err) {
			t.Errorf("%s must be gone: %v", p, err)
		}
	}
	// A lower limit after the restart applies at once.
	s3, err := Open(dir, Limits{MaxBytes: 2})
	if err != nil {
		t.Fatal(err)
	}
	if st := s3.Stats(); st.Items != 0 || st.UsedBytes != 0 {
		t.Fatalf("lower limit: %+v", st)
	}
}

func TestShrinkGivesUpTheLeastRecentlyPulledFirst(t *testing.T) {
	s, now, _ := testStore(t, Limits{MaxBytes: 1000})
	a := put(t, s, "aaaaaaaaaa")
	*now = now.Add(time.Minute)
	b := put(t, s, "bbbbbbbbbb")
	if freed := s.Shrink(5); freed != 10 {
		t.Fatalf("freed %d", freed)
	}
	if _, ok := s.Has(a); ok {
		t.Fatal("a must go first")
	}
	if _, ok := s.Has(b); !ok {
		t.Fatal("b must stay")
	}
	if freed := s.Shrink(100); freed != 10 {
		t.Fatalf("freed %d", freed)
	}
}
