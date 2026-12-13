package capacity

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetectReadsMemoryAndRenderNodes(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "proc/meminfo"), "MemTotal:       16303428 kB\nMemFree: 1 kB\n")
	write(t, filepath.Join(root, "sys/class/drm/renderD128/device/vendor"), "0x8086\n")
	write(t, filepath.Join(root, "sys/class/drm/renderD129/device/vendor"), "0x1234\n")
	write(t, filepath.Join(root, "sys/class/drm/card0/device/vendor"), "0x10de\n")
	c := Detect(root)
	if c.MemoryMB != 15921 || c.CPUs < 1 {
		t.Fatalf("got %+v", c)
	}
	if !reflect.DeepEqual(c.GPUs, []string{"intel", "0x1234"}) {
		t.Fatalf("gpus %v", c.GPUs)
	}
	if !c.Has("gpu") || !c.Has("gpu:intel") || c.Has("gpu:nvidia") || c.Has("ssd") {
		t.Fatal("Has")
	}
}

func TestNoGPUWithoutRenderNodes(t *testing.T) {
	if c := Detect(t.TempDir()); c.Has("gpu") || c.MemoryMB != 0 {
		t.Fatalf("got %+v", c)
	}
}

func TestNvidiaWithoutRenderNode(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "proc/driver/nvidia/gpus/0000:01:00.0/information"), "Model: GeForce RTX 3060\n")
	if c := Detect(root); !c.Has("gpu:nvidia") || len(c.GPUs) != 1 {
		t.Fatalf("got %+v", c)
	}
}

func TestWSLGPUThroughDxg(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "sys/class/misc/dxg/dev"), "10:124\n")
	if c := Detect(root); !c.Has("gpu") || !c.Has("gpu:wsl") || c.Has("gpu:nvidia") || len(c.GPUs) != 1 {
		t.Fatalf("got %+v", c)
	}
}
