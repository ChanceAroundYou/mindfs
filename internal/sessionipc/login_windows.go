package sessionipc

import (
	"golang.org/x/sys/windows"
	"net"
)

// Only a service in session zero can distinguish a separately logged-in
// desktop from its own subprocesses. PID owner SID is checked by openProcess.
func CanMapLogin() bool {
	var sid uint32
	return windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sid) == nil && sid == 0
}

func HasLogin() bool {
	var sid uint32
	return windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sid) == nil && sid > 0
}

func VerifiedLogin(c net.Conn) bool {
	if !CanMapLogin() {
		return false
	}
	pid, err := pipePeer(c, false)
	if err != nil {
		return false
	}
	h, err := openProcess(pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var sid uint32
	return windows.ProcessIdToSessionId(pid, &sid) == nil && sid > 0 && running(h)
}
