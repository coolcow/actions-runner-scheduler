package override

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestANodeReadsTheOverridesOfTheCoordinator(t *testing.T) {
	var keeps atomic.Bool
	var hits, notModified atomic.Int32
	keeps.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != HostPath || r.Header.Get("Authorization") != "Bearer box.token":
			w.WriteHeader(http.StatusUnauthorized)
		case !keeps.Load():
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_kept","message":"no"}}`))
		case r.Header.Get("If-None-Match") == `"v1"`:
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
		default:
			hits.Add(1)
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte(`{"overrides":[{"id":"x","hosts":["box"],"pause":true,"until":"2099-01-01T00:00:00Z","by":"a","why":"b"}]}`))
		}
	}))
	defer srv.Close()
	c := &Coordinator{URL: srv.URL + HostPath, Token: "box.token"}
	raw, _, err := c.Get(context.Background())
	if err != nil || !strings.Contains(string(raw), `"id":"x"`) {
		t.Fatalf("%s %v", raw, err)
	}
	// Unchanged, the coordinator answers 304 and the node keeps what it has.
	if c.Version() != "v1" || hits.Load() != 1 {
		t.Fatalf("version %q after %d reads", c.Version(), hits.Load())
	}
	if raw2, _, err := c.Get(context.Background()); err != nil || string(raw2) != string(raw) || notModified.Load() != 1 {
		t.Fatalf("second read: %s %v, %d times 304", raw2, err, notModified.Load())
	}
	if _, _, err := (&Coordinator{URL: srv.URL + HostPath, Token: "forged"}).Get(context.Background()); err == nil || errors.Is(err, ErrNotKept) {
		t.Fatalf("a refused token: %v", err)
	}
	// A plain 404, from a proxy or an older overview, is a failed read: the last overrides stay.
	if _, _, err := (&Coordinator{URL: srv.URL + "/elsewhere", Token: "box.token"}).Get(context.Background()); err == nil || errors.Is(err, ErrNotKept) {
		t.Fatalf("a 404 without the code: %v", err)
	}

	// Watch applies them, and none once the overview keeps none.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got, done := make(chan File), make(chan struct{})
	var logs bytes.Buffer
	go func() {
		defer close(done)
		Watch(ctx, c, Every(10*time.Millisecond), nil, func(f File) {
			select {
			case got <- f:
			case <-ctx.Done():
			}
		}, slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	if f := <-got; len(f.Active(time.Now())) != 1 {
		t.Fatalf("first read: %+v", f)
	}
	keeps.Store(false)
	for f := range got {
		if len(f.Overrides) == 0 {
			break
		}
	}
	cancel()
	<-done
	if !strings.Contains(logs.String(), "the overview keeps none") {
		t.Errorf("log: %s", logs.String())
	}
}
