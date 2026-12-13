package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/override"
)

func TestPrioSetListClear(t *testing.T) {
	var content []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/git/ref/heads/priority", r.URL.Path == "/repos/o/r":
		case r.URL.Path != "/repos/o/r/contents/priority.json":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == "GET" && content == nil:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == "GET":
			_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString(content), "sha": "s"})
		case r.Method == "PUT":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			content, _ = base64.StdEncoding.DecodeString(b["content"])
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runPrio(context.Background(), append([]string{"-repo", "o/r"}, args...), &out,
			&override.Source{API: srv.URL}, now)
		return out.String(), err
	}

	if _, err := run("set", "-id", "dist", "-classes", "web-e2e,web-check", "-exclusive", "-for", "3h", "-by", "thread", "-why", "release"); err != nil {
		t.Fatal(err)
	}
	out, err := run("list")
	if err != nil || !strings.Contains(out, "dist") || !strings.Contains(out, "web-e2e,web-check") || !strings.Contains(out, "exclusive") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := run("set", "-id", "x", "-classes", "a", "-priority", "1", "-for", "200h", "-by", "me", "-why", "w"); err == nil {
		t.Fatal("200h accepted")
	}
	if _, err := run("set", "-id", "x", "-classes", "a", "-for", "1h", "-by", "me", "-why", "w"); err == nil {
		t.Fatal("override without effect accepted")
	}
	if _, err := run("clear", "-id", "dist"); err != nil {
		t.Fatal(err)
	}
	if out, _ := run("list"); !strings.Contains(out, "no overrides") {
		t.Fatal(out)
	}
	if _, err := run("clear", "-id", "dist"); err == nil {
		t.Fatal("cleared twice")
	}
}
