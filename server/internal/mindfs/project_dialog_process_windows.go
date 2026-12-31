package mindfs

import (
	"errors"

	"golang.org/x/sys/windows"
)

func dialogProcessExited(pid int) bool {
	if pid <= 0 || uint64(pid) > 1<<32-1 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code != 259
}
