package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/override"
)

func TestCatalogChangeRestartsAndBadFileIsIgnored(t *testing.T) {
	example, err := os.ReadFile("examples/classes.json")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	file := string(example)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(file)), "sha": "x"})
	}))
	defer srv.Close()
	set := func(s string) { mu.Lock(); file = s; mu.Unlock() }

	local, err := config.Parse([]byte(`{"name":"x","catalog":{"repo":"o/config"}}`))
	if err != nil {
		t.Fatal(err)
	}
	w := &catalogWatch{src: &override.Source{API: srv.URL, Repo: "o/config", Branch: "priority", Path: "classes.json"},
		local: local, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h, err := w.load(context.Background(), false)
	if err != nil || len(h.Classes) != 2 {
		t.Fatalf("load: %v %+v", err, h)
	}

	restarted := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.watch(ctx, 5*time.Millisecond, func() { close(restarted) })
	set("{not json")
	time.Sleep(30 * time.Millisecond)
	select {
	case <-restarted:
		t.Fatal("restart on an invalid file")
	default:
	}
	set(strings.Replace(string(example), `"priority": 7`, `"priority": 8`, 1))
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("no restart after the classes changed")
	}
}
