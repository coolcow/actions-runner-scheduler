package view

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
)

type received struct {
	mu    sync.Mutex
	posts []http.Header
}

func (r *received) titles() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var t []string
	for _, h := range r.posts {
		t = append(t, h.Get("Title"))
	}
	return t
}

func TestAlertOnSilentHostAndWhenItIsBack(t *testing.T) {
	var got received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got.mu.Lock()
		got.posts = append(got.posts, req.Header.Clone())
		got.mu.Unlock()
	}))
	defer srv.Close()

	r, c := newRegistry(t)
	report(t, r, "secret", state("dev", config.LifetimePermanent, 0))
	report(t, r, "secret", state("desktop", config.LifetimeTemporary, 0))
	a := &Alerter{URL: srv.URL, Token: "hook", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	a.Check(ctx, r.Overview())
	if len(got.titles()) != 0 {
		t.Fatalf("alert while all fresh: %v", got.titles())
	}
	c.t = c.t.Add(2 * time.Minute)
	a.Check(ctx, r.Overview())
	a.Check(ctx, r.Overview())
	if tt := got.titles(); len(tt) != 1 || tt[0] != "dev stopped reporting" {
		t.Fatalf("silent: %v (want one alert for the permanent host, none for the idle temporary one)", tt)
	}
	if h := got.posts[0]; h.Get("Authorization") != "Bearer hook" || h.Get("Priority") != "high" {
		t.Fatalf("headers %v", h)
	}
	report(t, r, "secret", state("dev", config.LifetimePermanent, 0))
	a.Check(ctx, r.Overview())
	if tt := got.titles(); len(tt) != 2 || tt[1] != "dev is back" {
		t.Fatalf("back: %v", tt)
	}
}

func TestNoAlertForHostAlreadySilentAtStart(t *testing.T) {
	var got received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got.mu.Lock()
		got.posts = append(got.posts, req.Header.Clone())
		got.mu.Unlock()
	}))
	defer srv.Close()
	r, c := newRegistry(t)
	report(t, r, "secret", state("dev", config.LifetimePermanent, 0))
	c.t = c.t.Add(2 * time.Minute)
	a := &Alerter{URL: srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a.Check(context.Background(), r.Overview())
	if len(got.titles()) != 0 {
		t.Fatalf("alert for a host first seen silent: %v", got.titles())
	}
}

func TestAlertURLMustBeHTTP(t *testing.T) {
	if _, err := Parse([]byte(`{"alert":{"url":"ftp://x"}}`)); err == nil {
		t.Fatal("ftp alert url accepted")
	}
	if c, err := Parse([]byte(`{"alert":{"url":"https://ntfy.sh/topic"}}`)); err != nil || c.Alert.URL == "" {
		t.Fatalf("%v %+v", err, c)
	}
}
