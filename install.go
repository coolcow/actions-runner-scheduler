package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/runtime"
	"github.com/coolcow/arsch/internal/version"
)

// Installing a Windows node (docs/windows.md): `arsch.exe install` puts the program and its
// host.json into one directory, starts it at every logon of the user with an icon in the
// notification area and a status page instead of a window (winnode.go), lists it under the
// installed apps, and keeps the report token as an environment variable of the user.
// `arsch.exe uninstall` takes all of that away again, with the runners' copies and
// downloads. Nothing needs administrator rights.

// nodeFile tells whether the node runs: written when it starts, removed when it ends.
const nodeFile = "arsch.pid"

// startupName is the file in the user's Startup folder that starts the node at logon.
const startupName = "arsch.cmd"

// appEntry is the node's entry in the list of installed apps.
type appEntry struct {
	Name, Version, Publisher, URL, Location, Icon, Uninstall string
}

// installSys is what installing needs of the machine; tests replace it.
type installSys interface {
	executable() (string, error)
	startupDir() (string, error)
	userEnv(name string) string
	setUserEnv(name, value string) error
	deleteUserEnv(name string) error
	registerApp(appEntry) error
	unregisterApp() error
	// start runs the startup file now, as at logon.
	start(file string) error
	// alive says whether the process of a node file still runs.
	alive(runtime.ProcID) bool
	// runners counts the runners under dir that still run.
	runners(dir string) (int, error)
	// removeAfterExit deletes the files, then dir if empty, once this process has ended.
	removeAfterExit(dir string, files []string) error
	// noEcho hides what is typed on the console until the returned function runs.
	noEcho() func()
	// spawn starts exe with args detached from this process and its window, which it outlives,
	// with its output in the file log (the helper of an update).
	spawn(exe string, args []string, log string) error
}

// startupScript starts the node. Its window only shows for a moment: the node starts itself again
// without one, with an icon in the notification area (-tray, winnode.go).
func startupScript(exe, cfg string) string {
	return "@echo off\r\n" +
		"rem Starts the node of the Actions Runner Scheduler (arsch.exe uninstall removes this file).\r\n" +
		fmt.Sprintf("start \"Actions Runner Scheduler\" /min \"%s\" -tray -config \"%s\"\r\n", exe, cfg)
}

// runInstall installs the node into dir (config.StateDir, where the node keeps its runners).
func runInstall(dir string, args []string, sys installSys, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(out)
	cfgPath := fs.String("config", "", "the host.json to install (default: the one in -dir)")
	noStart := fs.Bool("no-start", false, "do not start the node now, only at the next logon")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("install: %q is no absolute path", dir)
	}
	cfg := filepath.Join(dir, "host.json")
	src := *cfgPath
	if src == "" {
		src = cfg
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("install: the node's configuration: %w (write it first, see examples/host-windows.json)", err)
	}
	host, err := config.Parse(raw)
	if err != nil {
		return fmt.Errorf("install: %s: %w", src, err)
	}
	if host.GitHubApp != nil && host.GitHubApp.PrivateKeyFile != "" {
		return errors.New(`install: host.json names the GitHub App's key, which every job on this node could read: sign in through the overview ("githubApp": {"viaOverview": true}) instead (docs/windows.md)`)
	}
	if running(sys, dir) {
		return errors.New("install: the node runs: quit it first from its icon in the notification area (runners with a job finish it), then install again")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	self, err := sys.executable()
	if err != nil {
		return err
	}
	exe := filepath.Join(dir, "arsch.exe")
	if !samePath(self, exe) {
		if err := copyFileTo(self, exe); err != nil {
			return fmt.Errorf("install: copy the program: %w", err)
		}
	}
	if !samePath(src, cfg) {
		if err := os.WriteFile(cfg, raw, 0o644); err != nil {
			return err
		}
	}
	lines := bufio.NewReader(in)
	for _, t := range nodeTokens(host) {
		if err := keepToken(sys, t.name, t.what, lines, out); err != nil {
			return err
		}
	}
	startup, err := sys.startupDir()
	if err != nil {
		return err
	}
	script := filepath.Join(startup, startupName)
	if err := os.WriteFile(script, []byte(startupScript(exe, cfg)), 0o644); err != nil {
		return fmt.Errorf("install: start at logon: %w", err)
	}
	if err := sys.registerApp(appEntry{Name: "Actions Runner Scheduler node", Version: version.Get(),
		Publisher: "arsch.dev", URL: "https://arsch.dev", Location: dir, Icon: exe,
		Uninstall: fmt.Sprintf("\"%s\" uninstall -pause", exe)}); err != nil {
		return fmt.Errorf("install: list under installed apps: %w", err)
	}
	fmt.Fprintf(out, "installed in %s; it starts at every logon (%s)\n", dir, script)
	if *noStart {
		return nil
	}
	if err := sys.start(script); err != nil {
		return fmt.Errorf("install: start: %w", err)
	}
	fmt.Fprintln(out, "started: its icon is in the notification area (perhaps behind the arrow beside the clock); a click on it opens the status page")
	return nil
}

// nodeToken is an environment variable with a secret the node needs at every start.
type nodeToken struct{ name, what string }

// nodeTokens are the variables host.json names: the report token, and the GitHub token when the
// node signs in without an app.
func nodeTokens(h *config.Host) []nodeToken {
	var out []nodeToken
	add := func(name, what string) {
		for _, t := range out {
			if t.name == name {
				return
			}
		}
		out = append(out, nodeToken{name, what})
	}
	if r := h.Report; r != nil {
		add(r.TokenEnv, "report token of "+r.URL)
	}
	if h.GitHubApp == nil {
		add(h.TokenEnv, "GitHub token of the node")
	}
	if o := h.Overrides; o != nil && o.TokenEnv != "" && h.GitHubApp == nil {
		add(o.TokenEnv, "GitHub token for the overrides of "+o.Repo)
	}
	if c := h.Catalog; c != nil && c.TokenEnv != "" && h.GitHubApp == nil {
		add(c.TokenEnv, "GitHub token for the classes of "+c.Repo)
	}
	return out
}

// keepToken stores a token as a variable of the user: the one this process has (which replaces
// a stored one), else the one stored already, else one typed in. An empty answer leaves it to be
// set later.
func keepToken(sys installSys, name, what string, in *bufio.Reader, out io.Writer) error {
	token := os.Getenv(name)
	stored := sys.userEnv(name)
	if token == "" && stored != "" {
		return nil
	}
	if token == "" {
		fmt.Fprintf(out, "%s (%s; not shown; empty: set it later): ", what, name)
		restore := sys.noEcho()
		line, _ := in.ReadString('\n')
		restore()
		fmt.Fprintln(out)
		token = strings.TrimSpace(line)
	}
	if token == "" {
		fmt.Fprintf(out, "note: set %s for this user before the node can start\n", name)
		return nil
	}
	// The node started now gets it from this process; windows started later from the user's.
	_ = os.Setenv(name, token)
	if token == stored {
		return nil
	}
	return sys.setUserEnv(name, token)
}

// runUninstall removes the node installed in dir.
func runUninstall(dir string, args []string, sys installSys, out io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(out)
	keepConfig := fs.Bool("keep-config", false, "keep host.json and the tokens it names")
	pause := fs.Bool("pause", false, "wait for Enter before a refusal ends (for the installed apps' Uninstall button)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	err := uninstall(dir, *keepConfig, sys, out)
	if err != nil && *pause {
		fmt.Fprintf(out, "%v\n\nPress Enter to close this window.", err)
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	return err
}

func uninstall(dir string, keepConfig bool, sys installSys, out io.Writer) error {
	if !filepath.IsAbs(dir) || filepath.Dir(dir) == dir {
		return fmt.Errorf("uninstall: %q must be an absolute path below a drive's root", dir)
	}
	if running(sys, dir) {
		return errors.New("uninstall: the node runs: quit it first from its icon in the notification area (runners with a job finish it), then uninstall again")
	}
	// Never stop a running job: a runner that still runs keeps its directory.
	if n, err := sys.runners(dir); err != nil {
		return fmt.Errorf("uninstall: %w", err)
	} else if n > 0 {
		return fmt.Errorf("uninstall: %d runners still run a job; uninstall again when they are done", n)
	}
	// Only the variables install kept, read from the host.json it installed.
	var tokens []nodeToken
	if raw, err := os.ReadFile(filepath.Join(dir, "host.json")); err == nil && !keepConfig {
		if h, err := config.Parse(raw); err == nil {
			tokens = nodeTokens(h)
		}
	}
	var errs []error
	if startup, err := sys.startupDir(); err == nil {
		if err := os.Remove(filepath.Join(startup, startupName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	errs = append(errs, sys.unregisterApp())
	for _, t := range tokens {
		errs = append(errs, sys.deleteUserEnv(t.name))
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	var later []string
	for _, e := range entries {
		name := e.Name()
		if keepConfig && name == "host.json" {
			continue
		}
		path := filepath.Join(dir, name)
		if name == "arsch.exe" {
			// The program may be the one running now.
			later = append(later, path)
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, err)
		}
	}
	if len(later) > 0 || !keepConfig {
		errs = append(errs, sys.removeAfterExit(dir, later))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("uninstall: %w", err)
	}
	fmt.Fprintf(out, "uninstalled from %s; caches a job kept in the user's profile stay (docs/windows.md)\n", dir)
	return nil
}

// running says whether the node of dir runs, by its node file.
func running(sys installSys, dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, nodeFile))
	if err != nil {
		return false
	}
	var id runtime.ProcID
	return json.Unmarshal(raw, &id) == nil && sys.alive(id)
}

// markRunning writes the node file of a running node; the returned function removes it.
func markRunning(dir string) func() {
	raw, _ := json.Marshal(runtime.ThisProcess())
	path := filepath.Join(dir, nodeFile)
	if os.MkdirAll(dir, 0o755) != nil || os.WriteFile(path, raw, 0o644) != nil {
		return func() {}
	}
	return func() { _ = os.Remove(path) }
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func copyFileTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
