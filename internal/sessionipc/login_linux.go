package sessionipc

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const unsetAuditID = "4294967295"

func auditField(pid int, name string) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", pid, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// An independently established kernel login, including its scripts, can
// use local_cli. Daemon descendants inherit the daemon's unset audit session.
// A daemon launched from an interactive login cannot enable this facility.
func independentLogin(uid int, login, session, daemon string) bool {
	_, err := strconv.ParseUint(session, 10, 32)
	return uid > 0 && daemon == unsetAuditID && login == strconv.Itoa(uid) && err == nil && session != unsetAuditID
}

func HasLogin() bool {
	return independentLogin(os.Geteuid(), auditField(os.Getpid(), "loginuid"), auditField(os.Getpid(), "sessionid"), unsetAuditID)
}

func CanMapLogin() bool {
	return os.Geteuid() > 0 && auditField(os.Getpid(), "loginuid") == unsetAuditID && auditField(os.Getpid(), "sessionid") == unsetAuditID
}

func VerifiedLogin(c net.Conn) bool {
	if !CanMapLogin() {
		return false
	}
	pid, fd, err := peer(c)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	return independentLogin(os.Geteuid(), auditField(pid, "loginuid"), auditField(pid, "sessionid"), auditField(os.Getpid(), "sessionid")) && live(fd)
}
