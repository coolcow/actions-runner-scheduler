package runtime

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// longRunning is a process with a child (cmd starts ping), so that stopping it must take the
// whole tree.
func longRunning(t *testing.T) []string {
	return []string{filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/c", "ping -n 120 127.0.0.1 >nul"}
}

func TestWindowsJobObjectStartsAndStopsTheTree(t *testing.T) {
	sys := osProcSys{}
	id, err := sys.start(t.TempDir(), longRunning(t), os.Environ(), procLimits{MemoryMB: 256, CPUs: 1}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !sys.alive(id) {
		t.Fatal("not alive after the start")
	}
	if sys.alive(ProcID{PID: id.PID, Created: id.Created + 1}) {
		t.Fatal("another process with the same pid counts as the runner")
	}
	if err := sys.kill(id); err != nil {
		t.Fatal(err)
	}
	if sys.alive(id) {
		t.Fatal("still alive")
	}
}

func TestWindowsAdoptedRunnerStopsWithoutItsJobObject(t *testing.T) {
	sys := osProcSys{}
	id, err := sys.start(t.TempDir(), longRunning(t), os.Environ(), procLimits{CPUs: 1, Burst: true}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// As after a restart of the node: the job object is not known.
	jobs.Lock()
	delete(jobs.byPID, id.PID)
	jobs.Unlock()
	if err := sys.kill(id); err != nil {
		t.Fatal(err)
	}
	if sys.alive(id) {
		t.Fatal("still alive")
	}
}
