//go:build !windows

package runtime

import (
	"errors"
	"io"
)

// osProcSys outside Windows: process classes run on Windows nodes only (config.Class.offeredOn).
type osProcSys struct{}

var errWindowsOnly = errors.New("process runners run on Windows nodes only")

func (osProcSys) start(string, []string, []string, procLimits, io.Writer) (procID, error) {
	return procID{}, errWindowsOnly
}
func (osProcSys) alive(procID) bool { return false }
func (osProcSys) kill(procID) error { return errWindowsOnly }
