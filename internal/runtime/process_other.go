//go:build !windows

package runtime

import (
	"errors"
	"io"
	"os"
)

// osProcSys outside Windows: process classes run on Windows nodes only (config.Class.offeredOn).
type osProcSys struct{}

var errWindowsOnly = errors.New("process runners run on Windows nodes only")

func (osProcSys) start(string, []string, []string, procLimits, io.Writer) (ProcID, error) {
	return ProcID{}, errWindowsOnly
}
func (osProcSys) alive(ProcID) bool { return false }
func (osProcSys) kill(ProcID) error { return errWindowsOnly }

func selfID() ProcID { return ProcID{PID: os.Getpid()} }
