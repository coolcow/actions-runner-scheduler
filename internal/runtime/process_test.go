package runtime

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

// runnerZip is a tiny stand-in for the runner release.
func runnerZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range map[string]string{"bin/Runner.Listener": "runner", "run.cmd": "@echo off"} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(f, body)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeGitHub serves a runner release; downloads counts the zip downloads.
func fakeGitHub(t *testing.T, zipBody []byte, digest string, downloads *atomic.Int32) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(zipBody)
	sha := hex.EncodeToString(sum[:])
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/actions/runner/releases/latest", "/repos/actions/runner/releases/tags/v2.330.0":
			d := ""
			if digest == "asset" {
				d = "sha256:" + sha
			}
			body := ""
			if digest == "notes" {
				body = "## SHA-256 Checksums\n<!-- BEGIN SHA win-x64 -->" + sha + "<!-- END SHA win-x64 -->\n"
			}
			fmt.Fprintf(w, `{"tag_name":"v2.330.0","body":%q,"assets":[{"name":"actions-runner-win-x64-2.330.0.zip","browser_download_url":%q,"digest":%q}]}`,
				body, srv.URL+"/dl/runner.zip", d)
		case "/dl/runner.zip":
			downloads.Add(1)
			_, _ = w.Write(zipBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunnerDistDownloadsChecksAndKeepsOneCopy(t *testing.T) {
	for _, digest := range []string{"asset", "notes"} {
		t.Run(digest, func(t *testing.T) {
			var downloads atomic.Int32
			srv := fakeGitHub(t, runnerZip(t), digest, &downloads)
			d := &RunnerDist{Dir: t.TempDir(), Platform: "win-x64", API: srv.URL}
			for range 2 {
				dir, ver, err := d.Ensure(context.Background(), "latest")
				if err != nil {
					t.Fatal(err)
				}
				if ver != "2.330.0" {
					t.Fatalf("version %s", ver)
				}
				if _, err := os.Stat(filepath.Join(dir, "bin", "Runner.Listener")); err != nil {
					t.Fatal(err)
				}
			}
			if downloads.Load() != 1 {
				t.Fatalf("%d downloads", downloads.Load())
			}
		})
	}
}

func TestRunnerDistRefusesAWrongChecksum(t *testing.T) {
	var downloads atomic.Int32
	srv := fakeGitHub(t, runnerZip(t), "asset", &downloads)
	srv.Config.Handler = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/dl/runner.zip" {
				_, _ = w.Write([]byte("tampered"))
				return
			}
			h.ServeHTTP(w, r)
		})
	}(srv.Config.Handler)
	d := &RunnerDist{Dir: t.TempDir(), Platform: "win-x64", API: srv.URL}
	if _, _, err := d.Ensure(context.Background(), "latest"); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("error %v", err)
	}
	entries, _ := os.ReadDir(d.Dir)
	if len(entries) != 0 {
		t.Fatalf("left behind %v", entries)
	}
}

func TestRunnerDistPrunesVersionsNobodyAsksFor(t *testing.T) {
	var downloads atomic.Int32
	srv := fakeGitHub(t, runnerZip(t), "asset", &downloads)
	now := time.Now()
	d := &RunnerDist{Dir: t.TempDir(), Platform: "win-x64", API: srv.URL, now: func() time.Time { return now }}
	old := filepath.Join(d.Dir, "2.320.0")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(old, readyMarker)
	_ = os.WriteFile(marker, nil, 0o644)
	_ = os.Chtimes(marker, now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	if _, _, err := d.Ensure(context.Background(), "2.330.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("an old version stayed")
	}
}

func TestUnzipStaysInItsDirectory(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, _ := w.Create("../evil")
	_, _ = io.WriteString(f, "x")
	_ = w.Close()
	file := filepath.Join(t.TempDir(), "a.zip")
	_ = os.WriteFile(file, buf.Bytes(), 0o644)
	if err := unzip(file, filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("unzip wrote outside its directory")
	}
}

// fakeSys records what Process asks of the operating system.
type fakeSys struct {
	next   int
	live   map[int]bool
	env    []string
	argv   []string
	limits procLimits
}

func (f *fakeSys) start(dir string, argv, env []string, limits procLimits, _ io.Writer) (ProcID, error) {
	f.next++
	f.live[f.next] = true
	f.argv, f.env, f.limits = argv, env, limits
	return ProcID{PID: f.next, Created: 42}, nil
}
func (f *fakeSys) alive(id ProcID) bool { return f.live[id.PID] && id.Created == 42 }
func (f *fakeSys) kill(id ProcID) error { delete(f.live, id.PID); return nil }

func TestProcessRunnerLivesInItsOwnDirectory(t *testing.T) {
	var downloads atomic.Int32
	srv := fakeGitHub(t, runnerZip(t), "asset", &downloads)
	sys := &fakeSys{live: map[int]bool{}}
	p := NewProcess(t.TempDir())
	p.Dist.API, p.Dist.Platform, p.sys = srv.URL, "win-x64", sys
	class := config.Class{Name: "win", Weight: 2, MemoryMB: 4096,
		Runner: config.Runner{Kind: config.KindProcess, Env: map[string]string{"FOO": "bar"}}}
	ctx := context.Background()
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", "node-secret")
	if err := p.Start(ctx, class, "win-a", "secret-jit"); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(sys.argv, func(a string) bool { return strings.Contains(a, "secret-jit") }) {
		t.Fatal("the JIT configuration is in the argument list")
	}
	if !slices.Contains(sys.env, "ACTIONS_RUNNER_INPUT_JITCONFIG=secret-jit") || !slices.Contains(sys.env, "FOO=bar") ||
		!slices.Contains(sys.env, "RUNNER_CPUS=2") {
		t.Fatalf("env %v", sys.env[len(sys.env)-5:])
	}
	if slices.ContainsFunc(sys.env, func(kv string) bool { return strings.Contains(kv, "node-secret") }) {
		t.Fatal("the node's own token reaches the job")
	}
	if !slices.ContainsFunc(sys.env, func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "PATH=") }) {
		t.Fatal("PATH is missing")
	}
	if sys.limits != (procLimits{MemoryMB: 4096, CPUs: 2}) {
		t.Fatalf("limits %+v", sys.limits)
	}
	dir := filepath.Join(p.Dir, "jobs", "win-a")
	if script := sys.argv[len(sys.argv)-1]; !strings.HasPrefix(script, dir) || !strings.Contains(script, "run.") {
		t.Fatalf("argv %v", sys.argv)
	}
	running, err := p.Running(ctx)
	if err != nil || !slices.Equal(running["win"], []string{"win-a"}) {
		t.Fatalf("running %v %v", running, err)
	}

	// The runner ends after its job: its directory goes.
	delete(sys.live, 1)
	if running, _ := p.Running(ctx); len(running) != 0 {
		t.Fatalf("running %v", running)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the directory of a finished runner stayed")
	}

	// Remove stops a runner and removes its directory.
	if err := p.Start(ctx, class, "win-b", "jit"); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove(ctx, "win-b"); err != nil {
		t.Fatal(err)
	}
	if len(sys.live) != 0 {
		t.Fatal("the runner still runs")
	}
	if err := p.Remove(ctx, "gone"); err != nil {
		t.Fatalf("removing a runner that is gone: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("%d downloads", downloads.Load())
	}
}

func TestProcessRefusesAContainerClass(t *testing.T) {
	p := NewProcess(t.TempDir())
	p.sys = &fakeSys{live: map[int]bool{}}
	if err := p.Start(context.Background(), config.Class{Name: "c", Runner: config.Runner{Image: "i"}}, "c-a", "jit"); err == nil {
		t.Fatal("started a container class as a process")
	}
}

func TestRunnerDistFallsBackToTheNewestOnDisk(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	d := &RunnerDist{Dir: t.TempDir(), Platform: "win-x64", API: srv.URL}
	for _, v := range []string{"2.9.0", "2.10.0", "2.11.0.part"} {
		_ = os.MkdirAll(filepath.Join(d.Dir, v), 0o755)
		_ = os.WriteFile(filepath.Join(d.Dir, v, readyMarker), nil, 0o644)
	}
	_, ver, err := d.Ensure(context.Background(), "latest")
	if err != nil || ver != "2.10.0" {
		t.Fatalf("version %q, %v", ver, err)
	}
	if _, _, err := d.Ensure(context.Background(), "2.12.0"); err == nil {
		t.Fatal("a pinned version that is neither here nor at GitHub")
	}
}
