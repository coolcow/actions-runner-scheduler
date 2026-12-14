//go:build windows

package capacity

import (
	"os"
	"testing"
)

func TestWindowsMemoryAndDisk(t *testing.T) {
	c := Detect("/")
	if c.MemoryMB <= 0 || c.OS() != "windows" {
		t.Fatalf("got %+v", c)
	}
	free, total, err := DiskSpace(os.TempDir())
	if err != nil || free <= 0 || total < free {
		t.Fatalf("disk %d of %d: %v", free, total, err)
	}
}
