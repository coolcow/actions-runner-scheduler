package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestHealthURL(t *testing.T) {
	for addr, want := range map[string]string{
		":8095":          "http://127.0.0.1:8095/healthz",
		"0.0.0.0:8095":   "http://127.0.0.1:8095/healthz",
		"[::]:8095":      "http://127.0.0.1:8095/healthz",
		"127.0.0.1:9000": "http://127.0.0.1:9000/healthz",
		"[::1]:9000":     "http://[::1]:9000/healthz",
		"localhost:9000": "http://localhost:9000/healthz",
	} {
		if got := healthURL(addr); got != want {
			t.Errorf("%s: %s, want %s", addr, got, want)
		}
	}
}

// The health check of the container asks the scheduler's own status server, and has nothing to
// ask when the host has none.
func TestHealthOfAsksTheStatusServer(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("asked %s", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	class := `"classes":[{"name":"check","repo":"https://github.com/example-org/app","labels":["x"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}}]`
	write := func(content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "host.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	with := write(`{"name":"build-1","statusAddr":":` + port + `",` + class + `}`)
	if got := healthOf(with); got != 0 {
		t.Fatalf("a scheduler whose loop runs: exit %d", got)
	}
	status = http.StatusServiceUnavailable
	if got := healthOf(with); got != 1 {
		t.Fatalf("a scheduler whose loop is stuck: exit %d", got)
	}
	srv.Close()
	if got := healthOf(with); got != 1 {
		t.Fatalf("a scheduler that does not answer: exit %d", got)
	}
	if got := healthOf(write(`{"name":"build-1",` + class + `}`)); got != 0 {
		t.Fatalf("a host without a status server: exit %d", got)
	}
	if got := healthOf(write(`{not json`)); got != 1 {
		t.Fatalf("a configuration that cannot be read: exit %d", got)
	}
}
