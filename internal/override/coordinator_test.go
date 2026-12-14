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
	keeps.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != HostPath || r.Header.Get("Authorization") != "Bearer box.token":
			w.WriteHeader(http.StatusUnauthorized)
		case !keeps.Load():
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_kept","message":"no"}}`))
		default:
			_, _ = w.Write([]byte(`{"overrides":[{"id":"x","hosts":["box"],"pause":true,"until":"2099-01-01T00:00:00Z","by":"a","why":"b"}]}`))
		}
	}))
	defer srv.Close()
	c := &Coordinator{URL: srv.URL + HostPath, Token: "box.token"}
	raw, _, err := c.Get(context.Background())
	if err != nil || !strings.Contains(string(raw), `"id":"x"`) {
		t.Fatalf("%s %v", raw, err)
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
		Watch(ctx, c, 10*time.Millisecond, func(f File) {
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
