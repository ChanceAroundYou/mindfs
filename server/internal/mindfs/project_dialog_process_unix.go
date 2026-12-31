//go:build !windows

package mindfs

import (
	"errors"
	"os"
	"syscall"
)

// Only a known absent PID is evidence. Failure to query it or a reused PID
// leaves the original request pending.
func dialogProcessExited(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return errors.Is(err, os.ErrProcessDone)
	}
	defer p.Release()
	err = p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}
