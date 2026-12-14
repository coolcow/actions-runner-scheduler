// Package imagecache is a node's own cache of Docker Hub images for the Docker daemons of its
// jobs (runner.docker): a pull-through registry mirror that keeps layers and manifests by their
// digest, within a size limit (docs/configuration.md "Image cache", ADR 0019).
package imagecache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Item is one layer, config or manifest the cache keeps, by its digest.
type Item struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	// MediaType is the Content-Type of a manifest; empty for a layer or config.
	MediaType string    `json:"mediaType,omitempty"`
	Used      time.Time `json:"used"`
}

// Errors of the store.
var (
	ErrFull   = errors.New("the image cache has no room for this: its limit or the disk's free space")
	ErrDigest = errors.New("the content does not match its digest")
	ErrSize   = errors.New("the size of the content is not known")
)

// Limits of the store.
type Limits struct {
	// MaxBytes is the most the cache keeps, downloads in progress included.
	MaxBytes int64
	// MinFreeBytes is what the cache always leaves free on its disk.
	MinFreeBytes int64
	// MaxAge removes an item nobody pulled for that long (0 = never).
	MaxAge time.Duration
}

// digestPattern is a sha256 digest, the only kind Docker Hub serves.
var digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// ValidDigest says whether d is a digest the cache can keep.
func ValidDigest(d string) bool { return digestPattern.MatchString(d) }

// Store keeps the cache's content in a directory:
//
//	index.json        the items and the last digest seen for each tag
//	blobs/<hex>       the content of an item, named by its sha256
//	tmp/              downloads in progress
type Store struct {
	dir    string
	limits Limits
	// Now is the clock and Free the free bytes of the disk; tests replace them.
	Now  func() time.Time
	Free func() (int64, error)

	mu    sync.Mutex
	items map[string]*Item
	// tags maps "<repository>:<tag>" to the digest Docker Hub last named for it, for when
	// Docker Hub cannot be asked.
	tags map[string]string
	// pending is room promised to downloads in progress.
	pending int64
	dirty   bool
	stats   counters
}

type counters struct {
	Hits, Misses, Saves, Evictions, Refused, ServedBytes int64
}

type index struct {
	Items []*Item           `json:"items"`
	Tags  map[string]string `json:"tags"`
}

// Open opens (or creates) the store in dir. Downloads that were in progress when the scheduler
// stopped are dropped, and files the index does not know are removed.
func Open(dir string, l Limits) (*Store, error) {
	s := &Store{dir: dir, limits: l, items: map[string]*Item{}, tags: map[string]string{}}
	s.Now = time.Now
	s.Free = func() (int64, error) { return freeBytes(dir) }
	if err := os.MkdirAll(s.path("blobs"), 0o700); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(s.path("tmp")); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.path("tmp"), 0o700); err != nil {
		return nil, err
	}
	var idx index
	raw, err := os.ReadFile(s.path("index.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &idx); err != nil {
			return nil, err
		}
	}
	for _, it := range idx.Items {
		if it == nil || !ValidDigest(it.Digest) {
			continue
		}
		if fi, err := os.Stat(s.blob(it.Digest)); err == nil && fi.Size() == it.Size {
			s.items[it.Digest] = it
		}
	}
	for t, d := range idx.Tags {
		if s.items[d] != nil {
			s.tags[t] = d
		}
	}
	// Files the index does not know: a crash between a rename and the next save.
	files, err := os.ReadDir(s.path("blobs"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if s.items["sha256:"+f.Name()] == nil {
			_ = os.RemoveAll(s.path("blobs", f.Name()))
		}
	}
	s.dirty = true
	return s, s.Sweep()
}

func (s *Store) path(parts ...string) string {
	return filepath.Join(append([]string{s.dir}, parts...)...)
}

// blob is the file of digest. A digest that is not a sha256 one, or that would leave the
// directory, gets a name that never exists.
func (s *Store) blob(digest string) string {
	dir := s.path("blobs")
	if !ValidDigest(digest) {
		return filepath.Join(dir, "invalid")
	}
	p := filepath.Clean(filepath.Join(dir, strings.TrimPrefix(digest, "sha256:")))
	if !strings.HasPrefix(p, dir+string(filepath.Separator)) {
		return filepath.Join(dir, "invalid")
	}
	return p
}

func (s *Store) usedLocked() int64 {
	n := s.pending
	for _, it := range s.items {
		n += it.Size
	}
	return n
}

// Get opens the content of digest. A pull (a GET, not a HEAD) counts as a hit or a miss and
// keeps the item from being the next to go. The file stays readable when the item is evicted
// meanwhile.
func (s *Store) Get(digest string, pull bool) (*os.File, Item, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.items[digest]
	var f *os.File
	if it != nil {
		var err error
		if f, err = os.Open(s.blob(digest)); err != nil {
			delete(s.items, digest)
			s.dirty = true
			it = nil
		}
	}
	if it == nil {
		if pull {
			s.stats.Misses++
		}
		return nil, Item{}, false
	}
	if pull {
		it.Used = s.Now()
		s.dirty = true
		s.stats.Hits++
		s.stats.ServedBytes += it.Size
	}
	return f, *it, true
}

// Has says whether the cache holds digest, without counting or touching it.
func (s *Store) Has(digest string) (Item, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it := s.items[digest]; it != nil {
		return *it, true
	}
	return Item{}, false
}

// Tag records that Docker Hub named digest for tag of repo.
func (s *Store) Tag(repo, tag, digest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tags[repo+":"+tag] != digest {
		s.tags[repo+":"+tag] = digest
		s.dirty = true
	}
}

// Resolve is the digest Docker Hub last named for tag of repo, if the cache still holds it.
func (s *Store) Resolve(repo, tag string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.tags[repo+":"+tag]
	return d, ok && s.items[d] != nil
}

// makeRoomLocked evicts the least recently used items until n more bytes fit within the limit
// and the disk's free space.
func (s *Store) makeRoomLocked(n int64) error {
	if n > s.limits.MaxBytes {
		return ErrFull
	}
	for {
		fits := s.usedLocked()+n <= s.limits.MaxBytes
		if fits {
			free, err := s.Free()
			// Room promised to downloads in progress is not written yet.
			fits = err != nil || free-s.pending-n >= s.limits.MinFreeBytes
		}
		if fits {
			return nil
		}
		old := s.lruLocked()
		if old == nil {
			return ErrFull
		}
		s.evictLocked(old)
	}
}

func (s *Store) lruLocked() *Item {
	var old *Item
	for _, it := range s.items {
		if old == nil || it.Used.Before(old.Used) {
			old = it
		}
	}
	return old
}

func (s *Store) evictLocked(it *Item) {
	delete(s.items, it.Digest)
	_ = os.Remove(s.blob(it.Digest))
	s.stats.Evictions++
	s.dirty = true
}

// Writer is a download into the cache: Write the content, then Commit it under its digest, or
// Abort.
type Writer struct {
	s    *Store
	f    *os.File
	h    hash.Hash
	size int64
	n    int64
	done bool
}

// Begin makes room for a download of size bytes. ErrFull when it cannot: the caller then
// passes the content on without keeping it.
func (s *Store) Begin(size int64) (*Writer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if size <= 0 {
		return nil, ErrSize
	}
	if err := s.makeRoomLocked(size); err != nil {
		s.stats.Refused++
		return nil, err
	}
	f, err := os.CreateTemp(s.path("tmp"), "dl-")
	if err != nil {
		return nil, err
	}
	s.pending += size
	return &Writer{s: s, f: f, h: sha256.New(), size: size}, nil
}

// Write writes content; more than the size Begin was given is an error.
func (w *Writer) Write(p []byte) (int, error) {
	if w.n+int64(len(p)) > w.size {
		return 0, errors.New("more content than announced")
	}
	n, err := w.f.Write(p)
	w.h.Write(p[:n])
	w.n += int64(n)
	return n, err
}

// Commit keeps the content under digest, if it is complete and matches it.
func (w *Writer) Commit(digest, mediaType string) error {
	if w.done {
		return errors.New("download already ended")
	}
	if w.n != w.size || "sha256:"+hex.EncodeToString(w.h.Sum(nil)) != digest {
		w.Abort()
		return ErrDigest
	}
	w.done = true
	s := w.s
	name := w.f.Name()
	err := w.f.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending -= w.size
	if err == nil {
		err = os.Rename(name, s.blob(digest))
	}
	if err != nil {
		_ = os.Remove(name)
		return err
	}
	if old := s.items[digest]; old != nil && mediaType == "" {
		// The same bytes fetched as a blob keep what they were fetched as a manifest.
		mediaType = old.MediaType
	}
	s.items[digest] = &Item{Digest: digest, Size: w.size, MediaType: mediaType, Used: s.Now()}
	s.stats.Saves++
	s.dirty = true
	return nil
}

// Abort drops the download; after Commit it does nothing.
func (w *Writer) Abort() {
	if w.done {
		return
	}
	w.done = true
	_ = w.f.Close()
	_ = os.Remove(w.f.Name())
	w.s.mu.Lock()
	w.s.pending -= w.size
	w.s.mu.Unlock()
}

// Put keeps small content (a manifest) under digest, when it matches it and there is room.
func (s *Store) Put(digest, mediaType string, content []byte) error {
	w, err := s.Begin(int64(len(content)))
	if err != nil {
		return err
	}
	if _, err := w.Write(content); err != nil {
		w.Abort()
		return err
	}
	return w.Commit(digest, mediaType)
}

// Shrink gives up the least recently pulled items until n bytes are freed or nothing is left,
// for the node's disk guard when Docker's disk runs low. It returns what it freed.
func (s *Store) Shrink(n int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var freed int64
	for freed < n {
		old := s.lruLocked()
		if old == nil {
			break
		}
		freed += old.Size
		s.evictLocked(old)
	}
	_ = s.saveLocked()
	return freed
}

// Sweep removes what nobody pulled for MaxAge, gives way when the disk is short of
// MinFreeBytes or the cache is over MaxBytes (a lower limit after a restart), forgets tags of
// removed items and saves the index.
func (s *Store) Sweep() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limits.MaxAge > 0 {
		old := s.Now().Add(-s.limits.MaxAge)
		for _, it := range s.items {
			if it.Used.Before(old) {
				s.evictLocked(it)
			}
		}
	}
	_ = s.makeRoomLocked(0)
	for t, d := range s.tags {
		if s.items[d] == nil {
			delete(s.tags, t)
			s.dirty = true
		}
	}
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	if !s.dirty {
		return nil
	}
	idx := index{Tags: s.tags}
	for _, it := range s.items {
		idx.Items = append(idx.Items, it)
	}
	sort.Slice(idx.Items, func(i, j int) bool { return idx.Items[i].Digest < idx.Items[j].Digest })
	raw, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	tmp := s.path("index.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path("index.json")); err != nil {
		return err
	}
	s.dirty = false
	return nil
}

// Stats is the state of a node's image cache, for the page, the API and the metrics.
type Stats struct {
	// MaxBytes is the limit and UsedBytes what the cache holds now, downloads included.
	MaxBytes  int64 `json:"maxBytes"`
	UsedBytes int64 `json:"usedBytes"`
	// FreeBytes is what is free on the cache's disk; absent when unknown.
	FreeBytes *int64 `json:"freeBytes,omitempty"`
	// MinFreeBytes is what the cache leaves free on its disk.
	MinFreeBytes int64 `json:"minFreeBytes"`
	// Items counts the layers, configs and manifests it holds.
	Items int `json:"items"`
	// Hits, Misses, Saves, Evictions and Refused count since the scheduler started: pulls of
	// a layer or manifest the cache held or not, items kept, items removed to make room or for
	// their age, and downloads not kept for want of room. ServedBytes is what jobs got from the
	// node instead of from Docker Hub.
	Hits        int64 `json:"hits"`
	Misses      int64 `json:"misses"`
	Saves       int64 `json:"saves"`
	Evictions   int64 `json:"evictions"`
	Refused     int64 `json:"refused"`
	ServedBytes int64 `json:"servedBytes"`
	// Error says why the cache does not work, when it does not; the daemons then pull from
	// Docker Hub.
	Error string `json:"error,omitempty"`
}

// Stats is the store's state now.
func (s *Store) Stats() Stats {
	free, ferr := s.Free()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{MaxBytes: s.limits.MaxBytes, UsedBytes: s.usedLocked(), MinFreeBytes: s.limits.MinFreeBytes,
		Items: len(s.items), Hits: s.stats.Hits, Misses: s.stats.Misses, Saves: s.stats.Saves,
		Evictions: s.stats.Evictions, Refused: s.stats.Refused, ServedBytes: s.stats.ServedBytes}
	if ferr == nil {
		st.FreeBytes = &free
	}
	return st
}

// freeBytes is what an unprivileged process may still write on the disk of dir.
func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil //nolint:unconvert // the field types differ between platforms
}

var _ io.Writer = (*Writer)(nil)
