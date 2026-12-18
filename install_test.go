package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/runtime"
)

// fakeInstall records what installing did to the machine.
type fakeInstall struct {
	exe, startup string
	env          map[string]string
	app          *appEntry
	started      string
	live         bool
	runnersLeft  int
	later        []string
	spawned      []string
	spawnErr     error
}

func (f *fakeInstall) executable() (string, error) { return f.exe, nil }
func (f *fakeInstall) startupDir() (string, error) { return f.startup, nil }
func (f *fakeInstall) userEnv(n string) string     { return f.env[n] }
func (f *fakeInstall) setUserEnv(n, v string) error {
	f.env[n] = v
	return nil
}
func (f *fakeInstall) deleteUserEnv(n string) error {
	delete(f.env, n)
	return nil
}
func (f *fakeInstall) registerApp(e appEntry) error { f.app = &e; return nil }
func (f *fakeInstall) unregisterApp() error         { f.app = nil; return nil }
func (f *fakeInstall) start(file string) error      { f.started = file; return nil }
func (f *fakeInstall) alive(runtime.ProcID) bool    { return f.live }
func (f *fakeInstall) runners(string) (int, error)  { return f.runnersLeft, nil }
func (f *fakeInstall) noEcho() func()               { return func() {} }
func (f *fakeInstall) spawn(exe string, args []string, _ string) error {
	f.spawned = append([]string{exe}, args...)
	return f.spawnErr
}
func (f *fakeInstall) removeAfterExit(_ string, files []string) error {
	f.later = files
	return nil
}

const windowsHost = `{"name":"win-1","report":{"url":"https://runners.example.com/api/report"},"githubApp":{"viaOverview":true},
 "classes":[{"name":"w","repo":"https://github.com/example-org/app","labels":["windows"],"weight":1,"runner":{"kind":"process"}}]}`

func newFakeInstall(t *testing.T) (*fakeInstall, string, string) {
	t.Helper()
	// keepToken reads and sets the process's variable; keep it to the test.
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", "")
	root := t.TempDir()
	exe := filepath.Join(root, "Downloads", "arsch.exe")
	_ = os.MkdirAll(filepath.Dir(exe), 0o755)
	_ = os.WriteFile(exe, []byte("program"), 0o755)
	cfg := filepath.Join(root, "Downloads", "host.json")
	_ = os.WriteFile(cfg, []byte(windowsHost), 0o644)
	startup := filepath.Join(root, "Startup")
	_ = os.MkdirAll(startup, 0o755)
	return &fakeInstall{exe: exe, startup: startup, env: map[string]string{}}, filepath.Join(root, "arsch"), cfg
}

func TestInstallPutsEverythingInOneDirectoryAndUninstallTakesItAway(t *testing.T) {
	sys, dir, cfg := newFakeInstall(t)
	var out strings.Builder
	if err := runInstall(dir, []string{"-config", cfg}, sys, strings.NewReader("tok-123\n"), &out); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"arsch.exe", "host.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	script, err := os.ReadFile(filepath.Join(sys.startup, startupName))
	if err != nil || !strings.Contains(string(script), "/min") || !strings.Contains(string(script), filepath.Join(dir, "arsch.exe")) {
		t.Fatalf("startup script %q %v", script, err)
	}
	if !strings.Contains(string(script), `start "Actions Runner Scheduler" /min`) {
		t.Fatalf("window title in %q", script)
	}
	if !strings.Contains(string(script), " -tray -config ") {
		t.Fatalf("the node does not start without a window: %q", script)
	}
	if strings.Contains(string(script), "tok-123") {
		t.Fatal("the token is in the startup script")
	}
	if sys.env["RUNNER_SCHEDULER_REPORT_TOKEN"] != "tok-123" || sys.app == nil || sys.started == "" {
		t.Fatalf("env %v app %v started %q", sys.env, sys.app, sys.started)
	}
	if !strings.Contains(sys.app.Uninstall, "uninstall") {
		t.Fatalf("uninstall string %q", sys.app.Uninstall)
	}

	// The node ran and left its runners' directories behind.
	_ = os.MkdirAll(filepath.Join(dir, "jobs", "w-a"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "runner", "2.330.0"), 0o755)
	if err := runUninstall(dir, nil, sys, &out); err != nil {
		t.Fatal(err)
	}
	if sys.app != nil || len(sys.env) != 0 {
		t.Fatalf("app %v env %v", sys.app, sys.env)
	}
	if _, err := os.Stat(filepath.Join(sys.startup, startupName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the node still starts at logon")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "arsch.exe" || len(sys.later) != 1 {
		t.Fatalf("left %v, later %v", entries, sys.later)
	}
}

func TestInstallTakesTheTokenFromItsEnvironment(t *testing.T) {
	sys, dir, cfg := newFakeInstall(t)
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", "from-env")
	var out strings.Builder
	if err := runInstall(dir, []string{"-config", cfg, "-no-start"}, sys, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if sys.env["RUNNER_SCHEDULER_REPORT_TOKEN"] != "from-env" || sys.started != "" {
		t.Fatalf("env %v started %q", sys.env, sys.started)
	}
}

func TestInstallRefusesTheAppKeyOnTheNode(t *testing.T) {
	sys, dir, cfg := newFakeInstall(t)
	withKey := strings.Replace(windowsHost, `{"viaOverview":true}`, `{"clientId":"Iv1","privateKeyFile":"C:\\key.pem"}`, 1)
	_ = os.WriteFile(cfg, []byte(withKey), 0o644)
	if err := runInstall(dir, []string{"-config", cfg}, sys, strings.NewReader(""), &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("error %v", err)
	}
}

func TestUninstallLeavesARunningNodeAndRunningJobsAlone(t *testing.T) {
	sys, dir, cfg := newFakeInstall(t)
	if err := runInstall(dir, []string{"-config", cfg, "-no-start"}, sys, strings.NewReader("\n"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, nodeFile), []byte(`{"pid":7,"created":1}`), 0o644)
	sys.live = true
	if err := runUninstall(dir, nil, sys, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "quit it first") {
		t.Fatalf("error %v", err)
	}
	sys.live = false
	sys.runnersLeft = 1
	if err := runUninstall(dir, nil, sys, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "still run a job") {
		t.Fatalf("error %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "host.json")); err != nil {
		t.Fatal("a refused uninstall removed something")
	}
	sys.runnersLeft = 0
	if err := runUninstall(dir, []string{"-keep-config"}, sys, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "host.json")); err != nil {
		t.Fatal("-keep-config removed host.json")
	}
}

func TestInstallReplacesAStoredTokenWithANewOne(t *testing.T) {
	sys, dir, cfg := newFakeInstall(t)
	sys.env["RUNNER_SCHEDULER_REPORT_TOKEN"] = "old"
	if err := runInstall(dir, []string{"-config", cfg, "-no-start"}, sys, strings.NewReader(""), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if sys.env["RUNNER_SCHEDULER_REPORT_TOKEN"] != "old" {
		t.Fatal("a stored token went without a new one")
	}
	t.Setenv("RUNNER_SCHEDULER_REPORT_TOKEN", "new")
	if err := runInstall(dir, []string{"-no-start"}, sys, strings.NewReader(""), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if sys.env["RUNNER_SCHEDULER_REPORT_TOKEN"] != "new" {
		t.Fatalf("env %v", sys.env)
	}
}

func TestInstallKeepsTheGitHubTokenOfANodeWithoutApp(t *testing.T) {
	sys, dir, cfg := newFakeInstall(t)
	t.Setenv("GITHUB_RUNNER_ACCESS_TOKEN", "")
	noApp := strings.Replace(windowsHost, `"githubApp":{"viaOverview":true},`, "", 1)
	_ = os.WriteFile(cfg, []byte(noApp), 0o644)
	if err := runInstall(dir, []string{"-config", cfg, "-no-start"}, sys, strings.NewReader("rep\ngh\n"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if sys.env["RUNNER_SCHEDULER_REPORT_TOKEN"] != "rep" || sys.env["GITHUB_RUNNER_ACCESS_TOKEN"] != "gh" {
		t.Fatalf("env %v", sys.env)
	}
}
