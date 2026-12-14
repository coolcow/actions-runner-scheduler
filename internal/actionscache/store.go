package actionscache

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Entry is one saved cache archive.
type Entry struct {
	ID      int64     `json:"id"`
	Repo    string    `json:"repo"`
	Scope   string    `json:"scope"`
	Key     string    `json:"key"`
	Version string    `json:"version"`
	Size    int64     `json:"size"`
	Parts   int       `json:"parts"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used"`
}

// upload is an archive being saved: its blocks, until the job commits them and finalizes.
type upload struct {
	Entry
	blocks    map[string]block // block id → its file, written but not committed
	files     int              // block files handed out so far
	writing   int              // blocks being written now
	committed bool
	last      time.Time
}

func (u *upload) bytes() int64 {
	if u.committed {
		return u.Size
	}
	var n int64
	for _, b := range u.blocks {
		n += b.size
	}
	return n
}

// Errors of the store.
var (
	ErrExists   = errors.New("a cache entry with this key and version is already saved or being saved")
	ErrNotFound = errors.New("no such cache entry or upload")
	ErrFull     = errors.New("the cache has no room for this: its limit or the disk's free space")
	ErrState    = errors.New("the upload is not ready for this")
)

// Limits of the store.
type Limits struct {
	// MaxBytes is the most the cache keeps, uploads in progress included.
	MaxBytes int64
	// MinFreeBytes is what the cache always leaves free on its disk.
	MinFreeBytes int64
	// MaxAge removes an entry nobody restored for that long (0 = never).
	MaxAge time.Duration
}

// uploadIdle is how long an upload may stay without a new block before it is dropped.
const uploadIdle = time.Hour

// Store keeps the cache's archives in a directory:
//
//	index.json          the entries
//	entries/<id>/<n>    the parts of an entry, in order
//	uploads/<id>/b<n>   the blocks of an upload in progress, numbered as they arrive
//
// An entry's parts are the blocks of its upload, renamed in the committed order, so committing
// copies nothing and never needs the room twice.
type Store struct {
	dir    string
	limits Limits
	// Now is the clock and Free the free bytes of the disk; tests replace them.
	Now  func() time.Time
	Free func() (int64, error)

	mu      sync.Mutex
	entries map[int64]*Entry
	uploads map[int64]*upload
	// pending is room promised to blocks being written.
	pending int64
	dirty   bool
	stats   counters
}

type counters struct {
	Hits, Misses, Saves, Evictions, Refused int64
}

// Open opens (or creates) the store in dir. Uploads that were in progress when the scheduler
// stopped are dropped, and files the index does not know are removed.
func Open(dir string, l Limits) (*Store, error) {
	s := &Store{dir: dir, limits: l, entries: map[int64]*Entry{}, uploads: map[int64]*upload{}}
	s.Now = time.Now
	s.Free = func() (int64, error) { return freeBytes(dir) }
	for _, d := range []string{dir, s.path("entries"), s.path("uploads")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	if err := os.RemoveAll(s.path("uploads")); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.path("uploads"), 0o700); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(s.path("index.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var list []*Entry
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("actions cache index: %w", err)
		}
		for _, e := range list {
			s.entries[e.ID] = e
		}
	}
	// Files without an entry, and entries without their files, go.
	names, err := os.ReadDir(s.path("entries"))
	if err != nil {
		return nil, err
	}
	onDisk := map[int64]bool{}
	for _, n := range names {
		id, err := strconv.ParseInt(n.Name(), 10, 64)
		if err != nil || s.entries[id] == nil {
			_ = os.RemoveAll(s.path("entries", n.Name()))
			continue
		}
		onDisk[id] = true
	}
	for id := range s.entries {
		if !onDisk[id] {
			delete(s.entries, id)
			s.dirty = true
		}
	}
	return s, s.saveLocked()
}

func (s *Store) path(parts ...string) string {
	return filepath.Join(append([]string{s.dir}, parts...)...)
}

func (s *Store) entryDir(id int64) string  { return s.path("entries", strconv.FormatInt(id, 10)) }
func (s *Store) uploadDir(id int64) string { return s.path("uploads", strconv.FormatInt(id, 10)) }

// newID is a random positive ID that JavaScript reads as an exact number (below 2^53).
func newID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:])&(1<<53-1)) | 1
}

// used is what the cache holds and has promised: entries, uploads and blocks being written.
func (s *Store) usedLocked() int64 {
	n := s.pending
	for _, e := range s.entries {
		n += e.Size
	}
	for _, u := range s.uploads {
		n += u.bytes()
	}
	return n
}

// Reserve starts an upload of key and version into the principal's own scope.
func (s *Store) Reserve(p Principal, key, version string) (int64, error) {
	scope := p.WriteScope()
	if scope == "" {
		return 0, ErrScope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	same := func(e Entry) bool {
		return e.Repo == p.Repo && e.Scope == scope && e.Key == key && e.Version == version
	}
	for _, e := range s.entries {
		if same(*e) {
			return 0, ErrExists
		}
	}
	for _, u := range s.uploads {
		if same(u.Entry) {
			if s.Now().Sub(u.last) < uploadIdle/4 {
				return 0, ErrExists
			}
			// An upload that stalled (a cancelled job) gives way to a new one.
			s.dropUploadLocked(u)
		}
	}
	now := s.Now()
	u := &upload{Entry: Entry{ID: newID(), Repo: p.Repo, Scope: scope, Key: key, Version: version, Created: now, Used: now},
		blocks: map[string]block{}, last: now}
	if err := os.MkdirAll(s.uploadDir(u.ID), 0o700); err != nil {
		return 0, err
	}
	s.uploads[u.ID] = u
	return u.ID, nil
}

// ErrScope: the token grants no scope for this.
var ErrScope = errors.New("the job's token grants no cache scope for this")

// makeRoomLocked makes room for n more bytes: it removes the least recently used entries until
// the cache stays within its limit and the disk keeps its free space, or refuses.
func (s *Store) makeRoomLocked(n int64) error {
	if n > s.limits.MaxBytes {
		s.stats.Refused++
		return ErrFull
	}
	free, ferr := s.Free()
	for {
		over := s.usedLocked()+n > s.limits.MaxBytes
		// Blocks being written are promised but not yet on the disk.
		short := ferr == nil && free-s.pending-n < s.limits.MinFreeBytes
		if !over && !short {
			return nil
		}
		victim := s.lruLocked()
		if victim == nil {
			s.stats.Refused++
			return ErrFull
		}
		free += victim.Size
		s.evictLocked(victim)
	}
}

func (s *Store) lruLocked() *Entry {
	var oldest *Entry
	for _, e := range s.entries {
		if oldest == nil || e.Used.Before(oldest.Used) || (e.Used.Equal(oldest.Used) && e.ID < oldest.ID) {
			oldest = e
		}
	}
	return oldest
}

func (s *Store) evictLocked(e *Entry) {
	delete(s.entries, e.ID)
	_ = os.RemoveAll(s.entryDir(e.ID))
	s.stats.Evictions++
	s.dirty = true
}

func (s *Store) dropUploadLocked(u *upload) {
	delete(s.uploads, u.ID)
	_ = os.RemoveAll(s.uploadDir(u.ID))
}

// block is a written block: its file in the upload's directory and its size.
type block struct {
	file int
	size int64
}

// blockFile is the file name of a block: numbered in the order they arrive, so nothing a
// client sends ends up in a path.
func blockFile(n int) string { return fmt.Sprintf("b%06d", n) }

// maxBlockID keeps block ids short, as Azure does (64 bytes before base64).
const maxBlockID = 128

// WriteBlock stores one block of an upload (blockID "" is the whole archive in one piece,
// which also commits it). n is the block's length, from Content-Length.
func (s *Store) WriteBlock(id int64, blockID string, r io.Reader, n int64) error {
	if n < 0 || len(blockID) > maxBlockID {
		return ErrState
	}
	s.mu.Lock()
	u := s.uploads[id]
	if u == nil || u.committed {
		s.mu.Unlock()
		return ErrNotFound
	}
	// A retried block replaces the first try.
	if old, ok := u.blocks[blockID]; ok {
		_ = os.Remove(filepath.Join(s.uploadDir(id), blockFile(old.file)))
		delete(u.blocks, blockID)
	}
	if err := s.makeRoomLocked(n); err != nil {
		s.mu.Unlock()
		return err
	}
	s.pending += n
	u.writing++
	u.files++
	file := u.files
	u.last = s.Now()
	s.mu.Unlock()

	name := filepath.Join(s.uploadDir(id), blockFile(file))
	written, err := writeFile(name, r, n)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending -= n
	u.writing--
	if s.uploads[id] != u || u.committed {
		_ = os.Remove(name)
		return ErrNotFound
	}
	if err != nil || written != n {
		_ = os.Remove(name)
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	if old, ok := u.blocks[blockID]; ok {
		// The same block, sent twice at once: the last one to arrive stays.
		_ = os.Remove(filepath.Join(s.uploadDir(id), blockFile(old.file)))
	}
	u.blocks[blockID] = block{file: file, size: n}
	u.last = s.Now()
	if blockID == "" {
		return s.commitLocked(u, []string{""})
	}
	return nil
}

func writeFile(name string, r io.Reader, n int64) (int64, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(f, io.LimitReader(r, n))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return written, err
}

// Commit puts the blocks of an upload in order; blocks it does not name are dropped.
func (s *Store) Commit(id int64, blockIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.uploads[id]
	if u == nil || u.committed {
		return ErrNotFound
	}
	if u.writing > 0 {
		// The list names what is written; a block still on its way is not.
		return ErrState
	}
	return s.commitLocked(u, blockIDs)
}

func (s *Store) commitLocked(u *upload, ids []string) error {
	seen := map[string]bool{}
	for _, b := range ids {
		if _, ok := u.blocks[b]; !ok || seen[b] {
			return ErrState
		}
		seen[b] = true
	}
	dir := s.uploadDir(u.ID)
	var size int64
	for i, b := range ids {
		if err := os.Rename(filepath.Join(dir, blockFile(u.blocks[b].file)), filepath.Join(dir, partName(i))); err != nil {
			return err
		}
		size += u.blocks[b].size
	}
	for b, blk := range u.blocks {
		if !seen[b] {
			_ = os.Remove(filepath.Join(dir, blockFile(blk.file)))
		}
	}
	u.blocks = nil
	u.Size, u.Parts, u.committed = size, len(ids), true
	u.last = s.Now()
	return nil
}

// partName sorts in order and never looks like a block file.
func partName(i int) string { return fmt.Sprintf("p%06d", i) }

// Finalize makes a committed upload an entry the next lookup finds. size, when not 0, must be
// the archive's size.
func (s *Store) Finalize(p Principal, key, version string, size int64) (Entry, error) {
	scope := p.WriteScope()
	if scope == "" {
		return Entry{}, ErrScope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var u *upload
	for _, x := range s.uploads {
		if x.Repo == p.Repo && x.Scope == scope && x.Key == key && x.Version == version {
			u = x
			break
		}
	}
	if u == nil {
		return Entry{}, ErrNotFound
	}
	if !u.committed || (size != 0 && size != u.Size) {
		s.dropUploadLocked(u)
		return Entry{}, ErrState
	}
	delete(s.uploads, u.ID)
	if err := os.Rename(s.uploadDir(u.ID), s.entryDir(u.ID)); err != nil {
		_ = os.RemoveAll(s.uploadDir(u.ID))
		return Entry{}, err
	}
	e := u.Entry
	e.Created, e.Used = s.Now(), s.Now()
	s.entries[e.ID] = &e
	s.stats.Saves++
	s.dirty = true
	return e, s.saveLocked()
}

// Lookup finds the entry a job restores: the primary key exactly, else for each restore key an
// exact match and then the newest entry whose key starts with it; each in the job's own scope
// first, then in the others it may read. Only entries of the job's repository and version count.
func (s *Store) Lookup(p Principal, key string, restoreKeys []string, version string) (Entry, bool) {
	scopes := p.ReadScopes()
	s.mu.Lock()
	defer s.mu.Unlock()
	var mine []*Entry
	for _, e := range s.entries {
		if e.Repo == p.Repo && e.Version == version && slices.Contains(scopes, e.Scope) {
			mine = append(mine, e)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].Created.After(mine[j].Created) })
	find := func(k string, prefix bool) *Entry {
		for _, sc := range scopes {
			for _, e := range mine {
				if e.Scope == sc && e.Key == k {
					return e
				}
			}
			if !prefix {
				continue
			}
			for _, e := range mine {
				if e.Scope == sc && strings.HasPrefix(e.Key, k) {
					return e
				}
			}
		}
		return nil
	}
	hit := find(key, false)
	for _, rk := range restoreKeys {
		if hit != nil {
			break
		}
		if rk != "" {
			hit = find(rk, true)
		}
	}
	if hit == nil {
		s.stats.Misses++
		return Entry{}, false
	}
	s.stats.Hits++
	hit.Used = s.Now()
	s.dirty = true
	return *hit, true
}

// Open opens an entry's archive for reading; the caller closes it.
func (s *Store) Open(id int64) (*Archive, Entry, error) {
	s.mu.Lock()
	e := s.entries[id]
	var copyOf Entry
	if e != nil {
		copyOf = *e
	}
	s.mu.Unlock()
	if e == nil {
		return nil, Entry{}, ErrNotFound
	}
	a := &Archive{}
	for i := 0; i < copyOf.Parts; i++ {
		f, err := os.Open(filepath.Join(s.entryDir(id), partName(i)))
		if err != nil {
			_ = a.Close()
			return nil, Entry{}, ErrNotFound
		}
		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			_ = a.Close()
			return nil, Entry{}, err
		}
		a.files = append(a.files, f)
		a.offsets = append(a.offsets, a.size)
		a.size += st.Size()
	}
	if a.size != copyOf.Size {
		_ = a.Close()
		return nil, Entry{}, ErrNotFound
	}
	return a, copyOf, nil
}

// Archive reads the parts of an entry as one file.
type Archive struct {
	files   []*os.File
	offsets []int64
	size    int64
}

// Size is the archive's length.
func (a *Archive) Size() int64 { return a.size }

// ReadAt reads across the parts.
func (a *Archive) ReadAt(p []byte, off int64) (int, error) {
	if off >= a.size {
		return 0, io.EOF
	}
	total := 0
	for len(p) > 0 && off < a.size {
		i := sort.Search(len(a.offsets), func(i int) bool { return a.offsets[i] > off }) - 1
		n, err := a.files[i].ReadAt(p, off-a.offsets[i])
		total += n
		off += int64(n)
		p = p[n:]
		if err != nil && !errors.Is(err, io.EOF) {
			return total, err
		}
		if n == 0 && err != nil {
			// A part shorter than when it was opened.
			return total, io.ErrUnexpectedEOF
		}
	}
	if len(p) > 0 {
		return total, io.EOF
	}
	return total, nil
}

// Close closes every part.
func (a *Archive) Close() error {
	for _, f := range a.files {
		_ = f.Close()
	}
	return nil
}

// Sweep removes what is too old (entries nobody restored within MaxAge, uploads that stalled)
// and what the disk can no longer give, and writes the index when it changed.
func (s *Store) Sweep() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	if s.limits.MaxAge > 0 {
		for _, e := range s.entries {
			if now.Sub(e.Used) > s.limits.MaxAge {
				s.evictLocked(e)
			}
		}
	}
	for _, u := range s.uploads {
		if now.Sub(u.last) > uploadIdle {
			s.dropUploadLocked(u)
		}
	}
	// Another program may have filled the disk, or the limit may have become smaller.
	_ = s.makeRoomLocked(0)
	return s.saveLocked()
}

// Shrink removes the least recently used entries until it freed at least n bytes or the cache
// holds none, for the node's disk guard when the disk runs low. Uploads in progress stay. It
// returns what it freed.
func (s *Store) Shrink(n int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var freed int64
	for freed < n {
		victim := s.lruLocked()
		if victim == nil {
			break
		}
		freed += victim.Size
		s.evictLocked(victim)
	}
	_ = s.saveLocked()
	return freed
}

func (s *Store) saveLocked() error {
	if !s.dirty {
		return nil
	}
	list := make([]*Entry, 0, len(s.entries))
	for _, e := range s.entries {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	raw, err := json.Marshal(list)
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

// Stats is the state of a node's Actions cache, for the page, the API and the metrics.
type Stats struct {
	// MaxBytes is the limit and UsedBytes what the cache holds now, uploads included.
	MaxBytes  int64 `json:"maxBytes"`
	UsedBytes int64 `json:"usedBytes"`
	// FreeBytes is what is free on the cache's disk; absent when unknown.
	FreeBytes *int64 `json:"freeBytes,omitempty"`
	// MinFreeBytes is what the cache leaves free on its disk.
	MinFreeBytes int64 `json:"minFreeBytes"`
	Entries      int   `json:"entries"`
	// Repositories counts the repositories with at least one entry.
	Repositories int `json:"repositories"`
	// Hits, Misses, Saves, Evictions and Refused count since the scheduler started: restores
	// that found an entry or not, archives saved, entries removed to make room or for their
	// age, and saves refused for want of room.
	Hits      int64 `json:"hits"`
	Misses    int64 `json:"misses"`
	Saves     int64 `json:"saves"`
	Evictions int64 `json:"evictions"`
	Refused   int64 `json:"refused"`
	// Error says why the cache does not work, when it does not; the runners then use
	// GitHub's cache.
	Error string `json:"error,omitempty"`
}

// Stats is the store's state now.
func (s *Store) Stats() Stats {
	free, ferr := s.Free()
	s.mu.Lock()
	defer s.mu.Unlock()
	repos := map[string]bool{}
	for _, e := range s.entries {
		repos[e.Repo] = true
	}
	st := Stats{MaxBytes: s.limits.MaxBytes, UsedBytes: s.usedLocked(), MinFreeBytes: s.limits.MinFreeBytes,
		Entries: len(s.entries), Repositories: len(repos),
		Hits: s.stats.Hits, Misses: s.stats.Misses, Saves: s.stats.Saves, Evictions: s.stats.Evictions, Refused: s.stats.Refused}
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
