package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

// Process starts runners of process classes (runner.kind "process", docs/windows.md): the
// official runner as a process of the node's user, each in a fresh copy of the runner under
// Dir/jobs/<runner>, which goes when the runner ends. On Windows each runner runs in a job
// object that caps its memory and CPU and takes all its child processes along when it is removed.
//
// There is no container: a job sees the machine with the rights of the node's user. That is
// why a process class counts as access to the machine and never runs a public repository's
// jobs (config.Class.HostAccess, ADR 0020).
type Process struct {
	// Dir holds the runner versions (Dir/runner) and the runners' directories (Dir/jobs).
	Dir  string
	Dist *RunnerDist
	// sys starts, watches and stops processes; the operating system's own when nil.
	sys procSys

	mu sync.Mutex
	// starting are runners whose directory is being made: Running leaves them alone.
	starting map[string]bool
}

// procSys is what Process needs of the operating system.
type procSys interface {
	// start runs argv in dir with env, within the limits, and returns its identity.
	start(dir string, argv, env []string, limits procLimits, log io.Writer) (ProcID, error)
	// alive says whether the process still runs.
	alive(id ProcID) bool
	// kill stops the process with all its children.
	kill(id ProcID) error
}

// ProcID names a process beyond the reuse of its pid: the pid with its start time.
type ProcID struct {
	PID     int   `json:"pid"`
	Created int64 `json:"created"`
}

// procLimits are a runner's limits: memory in MB (0 = none) and CPUs (0 = none); with burst
// the CPUs are a share, not a cap.
type procLimits struct {
	MemoryMB int
	CPUs     float64
	Burst    bool
}

// procState is what Dir/jobs/<runner>/arsch-runner.json keeps, so that a restarted node finds
// its runners again.
type procState struct {
	Class   string `json:"class"`
	Version string `json:"version"`
	ProcID
}

const stateFile = "arsch-runner.json"

// NewProcess is the Process of the node with runners under dir.
func NewProcess(dir string) *Process {
	return &Process{Dir: dir, Dist: &RunnerDist{Dir: filepath.Join(dir, "runner"), Platform: RunnerPlatform()}}
}

// RunnerPlatform is the platform part of the runner's release file for this node.
func RunnerPlatform() string {
	arch := "x64"
	if goruntime.GOARCH == "arm64" {
		arch = "arm64"
	}
	os := map[string]string{"windows": "win", "darwin": "osx"}[goruntime.GOOS]
	if os == "" {
		os = "linux"
	}
	return os + "-" + arch
}

func (p *Process) jobs() string { return filepath.Join(p.Dir, "jobs") }

func (p *Process) system() procSys {
	if p.sys != nil {
		return p.sys
	}
	return osProcSys{}
}

// Start makes a fresh copy of the runner for the job and starts it with the JIT configuration in
// its environment (never in its arguments).
func (p *Process) Start(ctx context.Context, class config.Class, name, jitConfig string) error {
	if !class.Runner.IsProcess() {
		return fmt.Errorf("class %s: not a process class", class.Name)
	}
	p.mu.Lock()
	if p.starting == nil {
		p.starting = map[string]bool{}
	}
	p.starting[name] = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.starting, name)
		p.mu.Unlock()
	}()

	src, version, err := p.Dist.Ensure(ctx, class.Runner.RunnerVersion())
	if err != nil {
		return err
	}
	dir := filepath.Join(p.jobs(), name)
	_ = os.RemoveAll(dir)
	if err := copyTree(src, dir); err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("copy runner %s: %w", version, err)
	}
	temp := filepath.Join(dir, "_temp")
	if err := os.MkdirAll(temp, 0o755); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	log, err := os.Create(filepath.Join(dir, "arsch-runner.log"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	defer log.Close()
	cpus := class.CPUs()
	env := processEnv(os.Environ(), class, temp, cpus)
	env = append(env, "ACTIONS_RUNNER_INPUT_JITCONFIG="+jitConfig)
	id, err := p.system().start(dir, runnerCommand(dir), env,
		procLimits{MemoryMB: class.MemoryMB, CPUs: cpus, Burst: class.Runner.Burst}, log)
	if err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("start runner %s: %w", name, err)
	}
	raw, _ := json.Marshal(procState{Class: class.Name, Version: version, ProcID: id})
	if err := os.WriteFile(filepath.Join(dir, stateFile), raw, 0o644); err != nil {
		_ = p.system().kill(id)
		_ = os.RemoveAll(dir)
		return err
	}
	return nil
}

// runnerCommand starts the runner through its run script, which starts the listener again after
// the runner updated itself, as the run.sh of a container does.
func runnerCommand(dir string) []string {
	if goruntime.GOOS != "windows" {
		return []string{filepath.Join(dir, "run.sh")}
	}
	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	}
	return []string{shell, "/d", "/c", filepath.Join(dir, "run.cmd")}
}

// systemEnv are the variables of the node's environment a runner gets: what Windows and the
// tools a job runs need, and nothing of the node's own (its tokens stay with it).
var systemEnv = []string{
	"ALLUSERSPROFILE", "APPDATA", "COMMONPROGRAMFILES", "COMMONPROGRAMFILES(X86)", "COMMONPROGRAMW6432",
	"COMPUTERNAME", "COMSPEC", "DRIVERDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "LOGONSERVER",
	"NUMBER_OF_PROCESSORS", "OS", "PATH", "PATHEXT", "PROCESSOR_ARCHITECTURE", "PROCESSOR_IDENTIFIER",
	"PROCESSOR_LEVEL", "PROCESSOR_REVISION", "PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)",
	"PROGRAMW6432", "PSMODULEPATH", "PUBLIC", "SYSTEMDRIVE", "SYSTEMROOT", "USERDOMAIN", "USERNAME",
	"USERPROFILE", "WINDIR", "HOME", "LANG", "TZ",
}

// processEnv is the environment of a runner: the system variables of the node's (systemEnv), the
// class's env, the job's temporary directory inside the runner's directory (so it goes with it)
// and RUNNER_CPUS.
func processEnv(base []string, class config.Class, temp string, cpus float64) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(systemEnv, strings.ToUpper(k)) {
			env = append(env, kv)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(class.Runner.Env)) {
		env = append(env, k+"="+class.Runner.Env[k])
	}
	return append(env, "TEMP="+temp, "TMP="+temp, "RUNNER_CPUS="+strconv.Itoa(int(cpus+0.5)))
}

// Running lists the runners that run, per class. The directories of runners that ended go, as a
// container started with --rm does.
func (p *Process) Running(context.Context) (map[string][]string, error) {
	byClass := map[string][]string{}
	entries, err := os.ReadDir(p.jobs())
	if errors.Is(err, fs.ErrNotExist) {
		return byClass, nil
	}
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	starting := maps.Clone(p.starting)
	p.mu.Unlock()
	for _, e := range entries {
		name := e.Name()
		if starting[name] {
			continue
		}
		dir := filepath.Join(p.jobs(), name)
		st, err := readState(dir)
		if err == nil && p.system().alive(st.ProcID) {
			byClass[st.Class] = append(byClass[st.Class], name)
			continue
		}
		if err != nil {
			// No state: a start that was cut off. Give a start under way of another process
			// of the node, if any, some time.
			if info, ierr := e.Info(); ierr == nil && time.Since(info.ModTime()) < 10*time.Minute {
				continue
			}
		}
		_ = removeTree(dir)
	}
	return byClass, nil
}

func readState(dir string) (procState, error) {
	var st procState
	raw, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(raw, &st)
}

// Remove stops a runner with all its processes and removes its directory; a runner that is
// already gone is no error. The manager removes only runners without a job.
func (p *Process) Remove(_ context.Context, name string) error {
	dir := filepath.Join(p.jobs(), name)
	if st, err := readState(dir); err == nil && p.system().alive(st.ProcID) {
		if err := p.system().kill(st.ProcID); err != nil {
			return fmt.Errorf("stop runner %s: %w", name, err)
		}
	}
	return removeTree(dir)
}

// removeTree removes a directory, retrying a few times: on Windows a file stays locked for a
// moment after the process that held it ended.
func removeTree(dir string) error {
	var err error
	for i := range 5 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(time.Duration(i+1) * 200 * time.Millisecond)
	}
	return err
}

// copyTree copies the runner's files from src into a new directory dst.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Name() == readyMarker {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, info.Mode())
	})
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Alive says whether the process still runs (on Windows; elsewhere never).
func Alive(id ProcID) bool { return osProcSys{}.alive(id) }

// ThisProcess names this process, for a file that tells others it runs.
func ThisProcess() ProcID { return selfID() }
