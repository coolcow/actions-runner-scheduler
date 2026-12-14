//go:build !windows

package capacity

// systemMemoryMB is 0 outside Windows: the memory comes from /proc/meminfo under the root.
func systemMemoryMB() int { return 0 }
