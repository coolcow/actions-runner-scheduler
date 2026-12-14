// Package capacity measures what a runner host can offer: CPU threads, memory and GPUs. The
// manager derives its budget from it and only offers classes whose requirements the host meets,
// so a host announces itself with its real capacity instead of a hand-written number.
package capacity

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Capacity is what Detect found.
type Capacity struct {
	CPUs     int `json:"cpus"`
	MemoryMB int `json:"memoryMB"`
	// GPUs lists the vendor of each render node (intel, amd, nvidia or the PCI id), plus "wsl" for
	// the GPU a WSL2 machine shares through /dev/dxg (Mesa d3d12, no render node).
	GPUs []string `json:"gpus"`
	// CPUModel and CPUMHz name the CPU and its highest clock, for information only: the
	// coordinator goes by the measured Speed.
	CPUModel string `json:"cpuModel,omitempty"`
	CPUMHz   int    `json:"cpuMHz,omitempty"`
	// GOOS is the node's operating system (runtime.GOOS); empty counts as linux.
	GOOS string `json:"-"`
}

// OS is the node's operating system, as runtime.GOOS names it.
func (c Capacity) OS() string {
	if c.GOOS == "" {
		return "linux"
	}
	return c.GOOS
}

// Has reports whether the host offers a feature named in Class.Requires.
func (c Capacity) Has(feature string) bool {
	switch {
	case feature == "gpu":
		return len(c.GPUs) > 0
	case strings.HasPrefix(feature, "gpu:"):
		for _, g := range c.GPUs {
			if g == strings.TrimPrefix(feature, "gpu:") {
				return true
			}
		}
	}
	return false
}

// Detect reads the host. root is "/" in production; tests pass a fake tree. Inside a container
// /proc/meminfo and /sys/class/drm still show the host, and runtime.NumCPU honours a cpuset.
func Detect(root string) Capacity {
	model, mhz := cpuModel(root)
	return Capacity{CPUs: runtime.NumCPU(), MemoryMB: memoryMB(root), GPUs: gpus(root), CPUModel: model, CPUMHz: mhz, GOOS: runtime.GOOS}
}

func memoryMB(root string) int {
	if mb := systemMemoryMB(); mb > 0 {
		return mb
	}
	f, err := os.Open(filepath.Join(root, "proc/meminfo"))
	if err != nil {
		return 0
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			kb, _ := strconv.Atoi(fields[1])
			return kb / 1024
		}
	}
	return 0
}

var vendors = map[string]string{"0x8086": "intel", "0x1002": "amd", "0x10de": "nvidia"}

// gpus lists one entry per DRM render node (what a browser in a container gets via /dev/dri).
// The proprietary NVIDIA driver creates render nodes only with nvidia-drm loaded, so an NVIDIA
// card without one is found through /proc/driver/nvidia/gpus. WSL2 has no render node: its GPU is
// the dxg device of the dxgkrnl driver, seen in sysfs also from inside the scheduler's container.
func gpus(root string) []string {
	out := renderNodes(root)
	for _, p := range []string{"sys/class/misc/dxg", "dev/dxg"} {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			out = append(out, "wsl")
			break
		}
	}
	if !slices.Contains(out, "nvidia") {
		cards, _ := filepath.Glob(filepath.Join(root, "proc/driver/nvidia/gpus/*"))
		for range cards {
			out = append(out, "nvidia")
		}
	}
	return out
}

func renderNodes(root string) []string {
	nodes, _ := filepath.Glob(filepath.Join(root, "sys/class/drm/renderD*"))
	sort.Strings(nodes)
	var out []string
	for _, n := range nodes {
		raw, err := os.ReadFile(filepath.Join(n, "device/vendor"))
		id := strings.TrimSpace(string(raw))
		if err != nil || id == "" {
			continue
		}
		if v, ok := vendors[id]; ok {
			id = v
		}
		out = append(out, id)
	}
	return out
}
