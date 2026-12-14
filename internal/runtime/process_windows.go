package runtime

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	goruntime "runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// osProcSys runs runners on Windows, each in a job object of its own: the job caps memory and
// CPU, and all child processes of the runner belong to it, so removing the runner takes them
// along. Processes a job starts with a new console or that break away are the job's business.
type osProcSys struct{}

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	createJobObject          = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	assignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	terminateJobObject       = kernel32.NewProc("TerminateJobObject")
)

const (
	createNoWindow          = 0x08000000
	createNewProcessGroup   = 0x00000200
	stillActive             = 259
	processQueryLimitedInfo = 0x1000
	processSetQuota         = 0x0100
	processTerminate        = 0x0001
	jobObjectExtendedLimit  = 9
	jobObjectCPURateControl = 15
	jobObjectLimitJobMemory = 0x200
	jobObjectCPURateEnable  = 0x1
	jobObjectCPURateHardCap = 0x4
)

type jobBasicLimit struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount, WriteOperationCount, OtherOperationCount uint64
	ReadTransferCount, WriteTransferCount, OtherTransferCount    uint64
}

type jobExtendedLimit struct {
	Basic                 jobBasicLimit
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type jobCPURate struct {
	ControlFlags uint32
	CPURate      uint32
}

// jobs are the job objects of the runners this process started, by pid. A runner adopted after
// a restart has none here and is stopped with taskkill /T instead.
var jobs = struct {
	sync.Mutex
	byPID map[int]syscall.Handle
}{byPID: map[int]syscall.Handle{}}

func (osProcSys) start(dir string, argv, env []string, limits procLimits, log io.Writer) (ProcID, error) {
	job, err := newJob(limits)
	if err != nil {
		return ProcID{}, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, log, log
	// No console: closing the node's window must not end a runner that has a job.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | createNewProcessGroup, HideWindow: true}
	if err := cmd.Start(); err != nil {
		syscall.CloseHandle(job)
		return ProcID{}, err
	}
	pid := cmd.Process.Pid
	h, err := syscall.OpenProcess(processSetQuota|processTerminate|processQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		_ = cmd.Process.Kill()
		syscall.CloseHandle(job)
		return ProcID{}, fmt.Errorf("open process %d: %w", pid, err)
	}
	defer syscall.CloseHandle(h)
	// The runner only reads its configuration in this moment; its job's processes come later,
	// inside the job object. (Starting it suspended would close even this gap, but os/exec
	// gives no handle to its thread to resume.)
	if r, _, err := assignProcessToJobObject.Call(uintptr(job), uintptr(h)); r == 0 {
		_ = cmd.Process.Kill()
		syscall.CloseHandle(job)
		return ProcID{}, fmt.Errorf("job object: %w", err)
	}
	created, err := creationTime(h)
	if err != nil {
		_ = cmd.Process.Kill()
		syscall.CloseHandle(job)
		return ProcID{}, err
	}
	jobs.Lock()
	jobs.byPID[pid] = job
	jobs.Unlock()
	go func() {
		_ = cmd.Wait()
		// The runner ended: whatever its job left running goes with it, so it neither keeps
		// room the planner thinks free nor holds files in the runner's directory.
		jobs.Lock()
		_, _, _ = terminateJobObject.Call(uintptr(job), 1)
		delete(jobs.byPID, pid)
		syscall.CloseHandle(job)
		jobs.Unlock()
	}()
	return ProcID{PID: pid, Created: created}, nil
}

func newJob(limits procLimits) (syscall.Handle, error) {
	r, _, err := createJobObject.Call(0, 0)
	if r == 0 {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	job := syscall.Handle(r)
	if limits.MemoryMB > 0 {
		info := jobExtendedLimit{JobMemoryLimit: uintptr(limits.MemoryMB) << 20}
		info.Basic.LimitFlags = jobObjectLimitJobMemory
		if r, _, err := setInformationJobObject.Call(uintptr(job), jobObjectExtendedLimit,
			uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
			syscall.CloseHandle(job)
			return 0, fmt.Errorf("job memory limit: %w", err)
		}
	}
	if limits.CPUs > 0 && !limits.Burst {
		// CpuRate is in hundredths of a percent of all of the machine's CPUs.
		rate := uint32(min(10000, max(1, limits.CPUs/float64(goruntime.NumCPU())*10000)))
		info := jobCPURate{ControlFlags: jobObjectCPURateEnable | jobObjectCPURateHardCap, CPURate: rate}
		if r, _, err := setInformationJobObject.Call(uintptr(job), jobObjectCPURateControl,
			uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
			syscall.CloseHandle(job)
			return 0, fmt.Errorf("job CPU limit: %w", err)
		}
	}
	return job, nil
}

func creationTime(h syscall.Handle) (int64, error) {
	var created, exited, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, fmt.Errorf("process times: %w", err)
	}
	return created.Nanoseconds(), nil
}

func (osProcSys) alive(id ProcID) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInfo, false, uint32(id.PID))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil || code != stillActive {
		return false
	}
	created, err := creationTime(h)
	return err == nil && created == id.Created
}

func (s osProcSys) kill(id ProcID) error {
	// The lock spans the call, so the handle cannot be closed and given to another runner's
	// job object in between.
	jobs.Lock()
	job, ok := jobs.byPID[id.PID]
	var terr error
	if ok {
		if r, _, err := terminateJobObject.Call(uintptr(job), 1); r == 0 {
			terr = fmt.Errorf("terminate job object: %w", err)
		}
	}
	jobs.Unlock()
	if terr != nil {
		return terr
	}
	if !ok {
		// Adopted after a restart: the job object is not known here, the process tree is.
		if out, err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(id.PID)).CombinedOutput(); err != nil && s.alive(id) {
			return fmt.Errorf("taskkill %d: %w: %s", id.PID, err, lastLines(out, 2))
		}
	}
	for range 50 {
		if !s.alive(id) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("process %d still runs", id.PID)
}

func selfID() ProcID {
	id := ProcID{PID: os.Getpid()}
	if h, err := syscall.GetCurrentProcess(); err == nil {
		id.Created, _ = creationTime(h)
	}
	return id
}
