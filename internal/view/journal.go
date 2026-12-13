package view

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/dispatch"
)

// JournalSource yields the coordinator's journal: what it did with the jobs, and why.
type JournalSource interface {
	// Journal returns the entries after seq, oldest first. Its epoch names the numbering: when
	// it changes, the entries start anew from 0.
	Journal(after int64) dispatch.Journal
}

// journal is the overview's copy of the coordinator's journal, numbered by the overview: it
// outlives a restart of the coordinator, whose numbers start anew.
type journal struct {
	epoch   string
	entries []dispatch.Entry
	seq     int64
	// theirs is the coordinator's epoch and last number read.
	theirs string
	after  int64
}

func newJournal() *journal {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return &journal{epoch: hex.EncodeToString(b)}
}

// keep the journal of the coordinator's answer; the caller holds the lock.
func (j *journal) take(a dispatch.Journal) {
	if a.Epoch != j.theirs {
		j.theirs, j.after = a.Epoch, 0
	}
	for _, e := range a.Entries {
		if e.Seq <= j.after {
			continue
		}
		j.after = e.Seq
		j.seq++
		e.Seq = j.seq
		j.entries = append(j.entries, e)
	}
	if over := len(j.entries) - maxJournal; over > 0 {
		j.entries = append(j.entries[:0:0], j.entries[over:]...)
	}
}

func (j *journal) since(after int64) dispatch.Journal {
	i := sort.Search(len(j.entries), func(i int) bool { return j.entries[i].Seq > after })
	return dispatch.Journal{Epoch: j.epoch, Entries: append([]dispatch.Entry{}, j.entries[i:]...)}
}

// maxJournal bounds the overview's copy of the journal.
const maxJournal = 5000

// Journal returns the coordinator's journal after seq, as the overview read it.
func (r *Registry) Journal(after int64) dispatch.Journal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.journal.since(after)
}

// WatchJournal reads the coordinator's journal every interval. It reaches the coordinator with
// the overview's key, as the page's settings do.
func (r *Registry) WatchJournal(ctx context.Context, base string, every time.Duration) {
	client := &http.Client{Timeout: 10 * time.Second}
	for {
		r.readJournal(ctx, client, base)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// readJournal reads what is new in the coordinator's journal once.
func (r *Registry) readJournal(ctx context.Context, client *http.Client, base string) {
	r.mu.Lock()
	after := r.journal.after
	r.mu.Unlock()
	a, err := readJournal(ctx, client, strings.TrimSuffix(base, "/")+dispatch.JournalPath, after, OverviewKey(r.token))
	if err != nil {
		return
	}
	r.mu.Lock()
	before := r.journal.seq
	r.journal.take(a)
	if r.journal.seq != before {
		r.changes.notify()
	}
	r.mu.Unlock()
}

func readJournal(ctx context.Context, c *http.Client, u string, after int64, key string) (dispatch.Journal, error) {
	var a dispatch.Journal
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"?after="+strconv.FormatInt(after, 10), nil)
	if err != nil {
		return a, err
	}
	req.Header.Set(OverviewKeyHeader, key)
	resp, err := c.Do(req)
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return a, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&a)
	return a, err
}

func serveJournal(src JournalSource) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		after, _ := strconv.ParseInt(req.URL.Query().Get("after"), 10, 64)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, src.Journal(after))
	}
}
