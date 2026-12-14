package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/runtime"
	"github.com/coolcow/arsch/internal/update"
	"github.com/coolcow/arsch/internal/version"
)

// Updates of a Windows node from the overview (docs/windows.md "Updates"): the node downloads
// arsch.exe of the target release, checks it, starts a copy of itself as the helper
// (`arsch.exe update-exe`) and ends; the helper puts the new program in place, starts it and
// goes back to the previous one when the new one does not stay up. Runners keep running and
// the new node adopts them.

// exeUpdate is what an update of a Windows node needs; tests replace parts of it.
type exeUpdate struct {
	dir, config string
	sys         installSys
	arch        string
	// fetch downloads the program of a release (GitHub.FetchExe); programVersion asks a program
	// for its version.
	fetch          func(ctx context.Context, tag, arch, dst string) error
	programVersion func(ctx context.Context, exe string) (string, error)
	// quit ends this node, as closing its window does.
	quit func()
	now  func() time.Time
	// current is this build's version.
	current string
}

// newExeUpdater wires the updates of a Windows node.
func newExeUpdater(ctx context.Context, cfg *config.Update, auth *signIn, configPath string, quit func(), log *slog.Logger) *update.Updater {
	token, tokenFunc := auth.reader(cfg.TokenEnv, cfg.Repo)
	gh := &update.GitHub{Repo: cfg.Repo, Token: token, TokenFunc: tokenFunc}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		abs = configPath
	}
	e := &exeUpdate{dir: config.StateDir, config: abs, sys: osInstall{}, arch: goruntime.GOARCH,
		fetch: gh.FetchExe, programVersion: programVersion, quit: quit, now: time.Now, current: version.Get()}
	u := &update.Updater{
		Auto: cfg.Auto, Current: version.Get(), CurrentScheduler: version.Scheduler, Log: log,
		Check: gh.Check, Newer: gh.Newer, Apply: e.apply,
	}
	e.resume(ctx, u, log)
	return u
}

// apply gets the update ready and hands it to the helper; it returns update.ErrHandedOver.
func (e *exeUpdate) apply(ctx context.Context, j update.Job) error {
	self, err := e.sys.executable()
	if err != nil {
		return err
	}
	if !samePath(self, filepath.Join(e.dir, update.ExeName)) {
		return fmt.Errorf("only an installed node updates itself, and this one runs %s, not %s (arsch.exe install, docs/windows.md)",
			self, filepath.Join(e.dir, update.ExeName))
	}
	stage := filepath.Join(e.dir, update.StageDir)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	staged := filepath.Join(stage, update.NewExe)
	if err := e.fetch(ctx, j.Version, e.arch, staged); err != nil {
		return err
	}
	// The release names the program by its checksum; the program must also say that it is the
	// version the update goes to.
	got, err := e.programVersion(ctx, staged)
	if err != nil {
		return fmt.Errorf("the new program does not start: %w", err)
	}
	if got != j.Version {
		return fmt.Errorf("the new program says it is %q, not %s: not installed", got, j.Version)
	}
	// The helper is the program that runs now: it works, so it can bring this version back.
	helper := filepath.Join(stage, update.HelperExe)
	if err := copyFileTo(self, helper); err != nil {
		return fmt.Errorf("copy the helper: %w", err)
	}
	if err := update.WriteRecord(e.dir, update.Record{Target: j.Version, Request: j.Request, Running: true, Time: e.now()}); err != nil {
		return err
	}
	args := []string{"update-exe", "-dir", e.dir, "-config", e.config, "-target", j.Version}
	if j.Request != "" {
		args = append(args, "-request", j.Request)
	}
	if err := e.sys.spawn(helper, args, filepath.Join(stage, update.HelperLog)); err != nil {
		_ = update.WriteRecord(e.dir, update.Record{Target: j.Version, Request: j.Request, Failed: true,
			Message: "start the helper: " + err.Error(), Time: e.now()})
		return fmt.Errorf("start the helper: %w", err)
	}
	e.quit()
	return update.ErrHandedOver
}

// resume tells the updater how the last update ended, from the helper's record; while the helper
// still watches this node, it looks again until the helper is done.
func (e *exeUpdate) resume(ctx context.Context, u *update.Updater, log *slog.Logger) {
	warned := false
	read := func() *update.Record {
		rec, err := update.ReadRecord(e.dir, e.now())
		if err != nil && !warned {
			log.Warn("record of the last update not read", "error", err)
			warned = true
		}
		if rec != nil && !rec.Running && rec.Failed && rec.Target == e.current {
			// This process is the target: the helper ended before it could say so.
			rec.Failed, rec.Message = false, "updated to "+rec.Target
		}
		return rec
	}
	rec := read()
	if rec == nil {
		return
	}
	u.Resume(*rec)
	if !rec.Running {
		return
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			if rec := read(); rec != nil && !rec.Running {
				u.Resume(*rec)
				log.Info("update confirmed", "target", rec.Target, "failed", rec.Failed)
				return
			}
		}
	}()
}

// programVersion runs `exe version`.
func programVersion(ctx context.Context, exe string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "version")
	// Only what Windows needs to start a program: none of the node's tokens.
	cmd.Env = systemEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// systemEnv is the environment without the variables that may carry secrets.
func systemEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(strings.ToUpper(kv), "=")
		switch k {
		case "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "TEMP", "TMP", "PATH", "PATHEXT", "COMSPEC":
			out = append(out, kv)
		}
	}
	return out
}

// runExeHelper is the helper of a Windows node's update: `arsch.exe update-exe -dir … -target …`.
func runExeHelper(ctx context.Context, args []string, sys installSys) error {
	fs := flag.NewFlagSet("update-exe", flag.ContinueOnError)
	dir := fs.String("dir", "", "the node's directory (arsch.exe, update\\arsch-new.exe)")
	cfg := fs.String("config", "", "the node's host.json")
	target := fs.String("target", "", "the version the update goes to")
	request := fs.String("request", "", "the page's request the update answers")
	settle := fs.Duration("settle", 30*time.Second, "how long the new node must run")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *cfg == "" || *target == "" {
		return errors.New("update-exe: -dir, -config and -target are required")
	}
	h := &update.ExeHelper{Dir: *dir, Config: *cfg, Target: *target, Request: *request,
		Node:  func() string { return nodeRunning(sys, *dir) },
		Start: func(exe, cfg string) error { return startNode(sys, *dir, exe, cfg) },
		Stop:  10 * time.Minute, Settle: *settle, Out: os.Stdout}
	fmt.Printf("%s updating the node in %s to %s\n", time.Now().Format(time.RFC3339), *dir, *target)
	return h.Run(ctx)
}

// nodeRunning names the process of the node of dir, "" when none runs.
func nodeRunning(sys installSys, dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, nodeFile))
	if err != nil {
		return ""
	}
	var id runtime.ProcID
	if json.Unmarshal(raw, &id) != nil || !sys.alive(id) {
		return ""
	}
	return fmt.Sprintf("%d@%d", id.PID, id.Created)
}

// startNode starts the node as its Startup file does: minimized in a window of its own.
func startNode(sys installSys, dir, exe, cfg string) error {
	script := filepath.Join(dir, update.StageDir, "start.cmd")
	if err := os.WriteFile(script, []byte(startupScript(exe, cfg)), 0o644); err != nil {
		return err
	}
	return sys.start(script)
}
