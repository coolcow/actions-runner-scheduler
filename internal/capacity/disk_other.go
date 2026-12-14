//go:build !windows

package capacity

import "syscall"

// DiskSpace is what an unprivileged process may still write on the disk of path, and the disk's
// size.
func DiskSpace(path string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := int64(st.Bsize) //nolint:unconvert // the field types differ between platforms
	return int64(st.Bavail) * bs, int64(st.Blocks) * bs, nil
}
