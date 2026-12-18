package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/update"
)

func newExeUpdate(t *testing.T) (*exeUpdate, *fakeInstall, *bool) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, update.ExeName)
	_ = os.WriteFile(exe, []byte("old"), 0o755)
	f := &fakeInstall{exe: exe}
	quit := false
	e := &exeUpdate{dir: dir, config: filepath.Join(dir, "host.json"), sys: f, arch: "amd64",
		fetch: func(_ context.Context, tag, arch, dst string) error {
			return os.WriteFile(dst, []byte("program "+tag+" "+arch), 0o755)
		},
		programVersion: func(_ context.Context, exe string) (string, error) {
			raw, err := os.ReadFile(exe)
			return strings.Fields(string(raw))[1], err
		},
		quit: func() { quit = true }, now: time.Now}
	return e, f, &quit
}

func TestExeUpdateHandsOverToTheHelper(t *testing.T) {
	e, f, quit := newExeUpdate(t)
	err := e.apply(context.Background(), update.Job{Version: "v1.2.0", Commit: "abc", Request: "r1"})
	if !errors.Is(err, update.ErrHandedOver) {
		t.Fatalf("err %v", err)
	}
	helper := filepath.Join(e.dir, update.StageDir, update.HelperExe)
	if got, _ := os.ReadFile(helper); string(got) != "old" {
		t.Fatalf("the helper is %q, not the running program", got)
	}
	want := []string{helper, "update-exe", "-dir", e.dir, "-config", e.config, "-target", "v1.2.0", "-request", "r1"}
	if strings.Join(f.spawned, " ") != strings.Join(want, " ") {
		t.Fatalf("spawned %v", f.spawned)
	}
	if !*quit {
		t.Fatal("the node did not end")
	}
	if r, _ := update.ReadRecord(e.dir, time.Now()); r == nil || !r.Running || r.Target != "v1.2.0" {
		t.Fatalf("record %+v", r)
	}
}

func TestExeUpdateRefusesAProgramOfAnotherVersion(t *testing.T) {
	e, f, quit := newExeUpdate(t)
	e.programVersion = func(context.Context, string) (string, error) { return "v1.1.0", nil }
	err := e.apply(context.Background(), update.Job{Version: "v1.2.0"})
	if err == nil || !strings.Contains(err.Error(), "not installed") || f.spawned != nil || *quit {
		t.Fatalf("err %v spawned %v quit %v", err, f.spawned, *quit)
	}
}

func TestExeUpdateNeedsAnInstalledNode(t *testing.T) {
	e, f, quit := newExeUpdate(t)
	f.exe = filepath.Join(t.TempDir(), "Downloads", "arsch-windows-amd64.exe")
	err := e.apply(context.Background(), update.Job{Version: "v1.2.0"})
	if err == nil || !strings.Contains(err.Error(), "installed") || *quit {
		t.Fatalf("err %v", err)
	}
}

func TestExeUpdateStaysWhenTheHelperDoesNotStart(t *testing.T) {
	e, f, quit := newExeUpdate(t)
	f.spawnErr = errors.New("access denied")
	err := e.apply(context.Background(), update.Job{Version: "v1.2.0"})
	if err == nil || errors.Is(err, update.ErrHandedOver) || *quit {
		t.Fatalf("err %v quit %v", err, *quit)
	}
	if r, _ := update.ReadRecord(e.dir, time.Now()); r == nil || r.Running || !r.Failed {
		t.Fatalf("record %+v", r)
	}
}

func TestNodeRunningAndStartNode(t *testing.T) {
	dir := t.TempDir()
	f := &fakeInstall{}
	if nodeRunning(f, dir) != "" {
		t.Fatal("a node without node file runs")
	}
	_ = os.WriteFile(filepath.Join(dir, nodeFile), []byte(`{"pid":42,"created":7}`), 0o644)
	if nodeRunning(f, dir) != "" {
		t.Fatal("a node whose process ended runs")
	}
	f.live = true
	if got := nodeRunning(f, dir); got != "42@7" {
		t.Fatalf("got %q", got)
	}
	_ = os.MkdirAll(filepath.Join(dir, update.StageDir), 0o755)
	if err := startNode(f, dir, `C:\arsch\arsch.exe`, `C:\arsch\host.json`); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.started)
	if !strings.Contains(string(raw), `/min "C:\arsch\arsch.exe" -tray -config "C:\arsch\host.json"`) {
		t.Fatalf("script %q", raw)
	}
}

func TestExeUpdateResumesFromTheRecord(t *testing.T) {
	e, _, _ := newExeUpdate(t)
	e.current = "v1.2.0"
	u := &update.Updater{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	// The helper ended before it could write how the update went, and this node is the target.
	_ = update.WriteRecord(e.dir, update.Record{Target: "v1.2.0", Running: true, Time: time.Now().Add(-time.Hour)})
	e.resume(context.Background(), u, u.Log)
	if st := u.Status(); st.State != update.Current || st.Target != "v1.2.0" {
		t.Fatalf("status %+v", st)
	}
	// A failed update to another version stays failed.
	_ = update.WriteRecord(e.dir, update.Record{Target: "v1.3.0", Failed: true, Message: "did not start", Time: time.Now()})
	e.resume(context.Background(), u, u.Log)
	if st := u.Status(); st.State != update.Failed || st.Message != "did not start" {
		t.Fatalf("status %+v", st)
	}
}
