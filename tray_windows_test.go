package main

import (
	goruntime "runtime"
	"testing"
	"unsafe"
)

func TestNotifyIconDataHasTheSizeWindowsExpects(t *testing.T) {
	// sizeof(NOTIFYICONDATAW) with the Vista fields: 976 bytes on 64-bit Windows.
	if goruntime.GOARCH == "amd64" || goruntime.GOARCH == "arm64" {
		if n := unsafe.Sizeof(notifyIconData{}); n != 976 {
			t.Fatalf("NOTIFYICONDATAW has %d bytes, want 976", n)
		}
	}
}

func TestTrayIconLoads(t *testing.T) {
	h, err := loadTrayIcon()
	if err != nil {
		t.Fatal(err)
	}
	procDestroyIcon.Call(h)
}
