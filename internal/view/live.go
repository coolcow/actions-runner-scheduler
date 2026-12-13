package view

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Live is a Source that tells when its data changed, for GET /api/events.
type Live interface {
	// Subscribe returns a channel that receives a value after every change (several changes in
	// a row may come as one) and the function that ends the subscription. It fails with
	// ErrTooManyStreams when too many listen already.
	Subscribe() (<-chan struct{}, func(), error)
}

// ErrTooManyStreams: the page has more open streams than maxStreams.
var ErrTooManyStreams = errors.New("too many open event streams")

// maxStreams bounds the open event streams of one overview: each is a browser tab.
const maxStreams = 64

// changes hands a signal to every subscriber; a subscriber that has not read the last one gets
// no second, so a burst of changes is one signal.
type changes struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func (c *changes) notify() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ch := range c.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (c *changes) subscribe() (<-chan struct{}, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.subs) >= maxStreams {
		return nil, nil, ErrTooManyStreams
	}
	if c.subs == nil {
		c.subs = map[chan struct{}]struct{}{}
	}
	ch := make(chan struct{}, 1)
	c.subs[ch] = struct{}{}
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.subs, ch)
			c.mu.Unlock()
		})
	}, nil
}

// Subscribe tells of every report of a node or of the updater, every new entry of the
// coordinator's journal and every update request.
func (r *Registry) Subscribe() (<-chan struct{}, func(), error) { return r.changes.subscribe() }

// Subscribe of the demo signals every ten seconds, as often as a node reports.
func (d *Demo) Subscribe() (<-chan struct{}, func(), error) {
	ch := make(chan struct{}, 1)
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	var once sync.Once
	return ch, func() { once.Do(func() { close(stop) }) }, nil
}

// Timing of the event stream. A variable, so tests can make it short.
var stream = struct {
	// gap is the least time between two change events: a burst of reports is one event.
	gap time.Duration
	// ping is how often a quiet stream sends a ping, so proxies keep it open and the page
	// sees that it still lives.
	ping time.Duration
	// life is how long one stream lasts; then the browser opens a new one (after retry), which
	// passes the login again.
	life time.Duration
	// retry is what the browser waits before it opens the stream again.
	retry time.Duration
}{gap: time.Second, ping: 20 * time.Second, life: 15 * time.Minute, retry: 3 * time.Second}

// serveEvents answers GET /api/events, a stream of Server-Sent Events: "change" when the data of
// /api/hosts, /api/history or /api/journal changed (the page then asks for them), and "ping" when
// nothing happened for a while. The events carry no data of their own.
func serveEvents(src Live) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		ch, cancel, err := src.Subscribe()
		if err != nil {
			w.Header().Set("Retry-After", "60")
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer cancel()
		rc := http.NewResponseController(w)
		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Accel-Buffering", "no") // nginx and others: pass every event on at once
		w.WriteHeader(http.StatusOK)
		send := func(s string) bool {
			_ = rc.SetWriteDeadline(time.Now().Add(stream.ping + 10*time.Second))
			if _, err := fmt.Fprint(w, s); err != nil {
				return false
			}
			return rc.Flush() == nil
		}
		if !send(fmt.Sprintf("retry: %d\n\n", stream.retry.Milliseconds())) {
			return
		}
		end := time.NewTimer(stream.life)
		defer end.Stop()
		ping := time.NewTicker(stream.ping)
		defer ping.Stop()
		var seq int64
		last := time.Time{}
		for {
			select {
			case <-req.Context().Done():
				return
			case <-end.C:
				return
			case <-ping.C:
				if !send("event: ping\ndata:\n\n") {
					return
				}
			case <-ch:
				if wait := stream.gap - time.Since(last); wait > 0 {
					select {
					case <-req.Context().Done():
						return
					case <-time.After(wait):
					}
				}
				select {
				case <-ch: // came while waiting: this event covers it
				default:
				}
				seq++
				last = time.Now()
				if !send(fmt.Sprintf("event: change\nid: %d\ndata:\n\n", seq)) {
					return
				}
				ping.Reset(stream.ping)
			}
		}
	}
}
