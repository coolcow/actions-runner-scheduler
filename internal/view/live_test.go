package view

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// readEvent reads the next event of a stream: its name ("" for the retry line alone).
func readEvent(t *testing.T, sc *bufio.Scanner) string {
	t.Helper()
	name, ok := nextEvent(sc)
	if !ok {
		t.Fatalf("stream ended: %v", sc.Err())
	}
	return name
}

func nextEvent(sc *bufio.Scanner) (string, bool) {
	name := ""
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			return name, true
		}
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
		}
	}
	return "", false
}

func TestEventsTellThePageOfEveryReport(t *testing.T) {
	stream.gap, stream.ping = 10*time.Millisecond, time.Hour
	t.Cleanup(func() { stream.gap, stream.ping = time.Second, 20*time.Second })
	r, _ := newRegistry(t)
	srv := httptest.NewServer(Handler(r, r, nil, Meta{}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || ct != "text/event-stream" ||
		resp.Header.Get("X-Accel-Buffering") != "no" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("answer %d %v", resp.StatusCode, resp.Header)
	}
	sc := bufio.NewScanner(resp.Body)
	if e := readEvent(t, sc); e != "" {
		t.Fatalf("first the retry time, got event %q", e)
	}
	for range 3 {
		report(t, r, "secret", state("build-1", "permanent", 1))
		if e := readEvent(t, sc); e != "change" {
			t.Fatalf("after a report: %q", e)
		}
	}
	// A burst of reports is one event, not one per report.
	stream.gap = 200 * time.Millisecond
	for range 5 {
		report(t, r, "secret", state("build-1", "permanent", 1))
	}
	if e := readEvent(t, sc); e != "change" {
		t.Fatalf("after a burst: %q", e)
	}
	got := make(chan string, 1)
	go func() {
		if e, ok := nextEvent(sc); ok {
			got <- e
		}
	}()
	select {
	case e := <-got:
		t.Fatalf("a second event %q for one burst", e)
	case <-time.After(400 * time.Millisecond):
	}
}

func TestEventsPingAQuietStreamAndEndAfterALifetime(t *testing.T) {
	stream.ping, stream.life = 20*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { stream.ping, stream.life = 20*time.Second, 15*time.Minute })
	r, _ := newRegistry(t)
	srv := httptest.NewServer(Handler(r, r, nil, Meta{}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	readEvent(t, sc)
	if e := readEvent(t, sc); e != "ping" {
		t.Fatalf("quiet stream: %q", e)
	}
	for sc.Scan() {
	}
	r.changes.mu.Lock()
	n := len(r.changes.subs)
	r.changes.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d subscriptions left after the stream ended", n)
	}
}

func TestEventStreamsAreBounded(t *testing.T) {
	r, _ := newRegistry(t)
	var ends []func()
	for range maxStreams {
		_, end, err := r.Subscribe()
		if err != nil {
			t.Fatal(err)
		}
		ends = append(ends, end)
	}
	if _, _, err := r.Subscribe(); !errors.Is(err, ErrTooManyStreams) {
		t.Fatalf("stream beyond the limit: %v", err)
	}
	rec := httptest.NewRecorder()
	Handler(r, r, nil, Meta{}).ServeHTTP(rec, httptest.NewRequest("GET", "/api/events", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("answer beyond the limit: %d", rec.Code)
	}
	ends[0]()
	ends[0]() // twice is harmless
	if _, _, err := r.Subscribe(); err != nil {
		t.Fatalf("a place came free: %v", err)
	}
}

func TestEventsOfJournalAndUpdateRequests(t *testing.T) {
	r, _ := newRegistry(t)
	report(t, r, "secret", state("build-1", "permanent", 1))
	ch, end, _ := r.Subscribe()
	defer end()
	signalled := func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"epoch":"e","entries":[{"seq":1,"time":"2026-11-09T12:00:00Z","kind":"offer"}]}`))
	}))
	defer journal.Close()
	r.readJournal(context.Background(), journal.Client(), journal.URL)
	if !signalled() {
		t.Fatal("no event for a new journal entry")
	}
	r.readJournal(context.Background(), journal.Client(), journal.URL)
	if signalled() {
		t.Fatal("an event although the journal has nothing new")
	}
	if err := r.RequestUpdate("build-1"); err == nil || !errors.Is(err, ErrNoUpdate) {
		// build-1 does not update from the overview: no request, no event
		t.Fatalf("request: %v", err)
	}
	if signalled() {
		t.Fatal("an event for a refused request")
	}
}

func TestDemoHasEventsAndAPageWithoutASourceHasNone(t *testing.T) {
	ch, end, err := NewDemo().Subscribe()
	if err != nil || ch == nil {
		t.Fatal(err)
	}
	end()
	end()
	type plain struct{ Source }
	rec := httptest.NewRecorder()
	Handler(plain{NewDemo()}, nil, nil, Meta{}).ServeHTTP(rec, httptest.NewRequest("GET", "/api/events", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("events without a live source: %d", rec.Code)
	}
}

func TestHistorySinceAnswersOnlyTheNewestPoints(t *testing.T) {
	r, c := newRegistry(t)
	for range 5 {
		report(t, r, "secret", loaded("dev", 1, 1, 0))
		c.t = c.t.Add(time.Minute)
	}
	get := func(q string) History {
		rec := httptest.NewRecorder()
		Handler(r, r, nil, Meta{}).ServeHTTP(rec, httptest.NewRequest("GET", "/api/history"+q, nil))
		var h History
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	all := get("?hours=1").Hosts["dev"]
	if len(all) != 5 {
		t.Fatalf("%d points", len(all))
	}
	tail := get("?hours=1&since=" + strconv.FormatInt(all[3].Time, 10)).Hosts["dev"]
	if len(tail) != 2 || tail[0].Time != all[3].Time || tail[1].Time != all[4].Time {
		t.Fatalf("since %d: %+v", all[3].Time, tail)
	}
	if n := len(get("?hours=1&since=x").Hosts["dev"]); n != 5 {
		t.Fatalf("a bad since is ignored: %d points", n)
	}
}
