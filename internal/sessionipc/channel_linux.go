package sessionipc

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const prefix = "@mindfs-cli-"

// Listen only enables the transport on kernels that can pin the connecting
// process itself. A recycled numeric PID must never authenticate a peer.
func Listen() (net.Listener, error) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	fd, err := unix.GetsockoptInt(pair[0], unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	if errors.Is(err, unix.ENOPROTOOPT) || errors.Is(err, unix.EINVAL) {
		return listenLinux(true)
	}
	if err != nil {
		return nil, err
	}
	unix.Close(fd)
	return listenLinux(false)
}

func listenLinux(compat bool) (net.Listener, error) {
	if compat {
		return listenCompat()
	}
	return net.Listen("unix", fmt.Sprintf("%s%d-%s", prefix, os.Getpid(), rand.Text()))
}

func peer(c net.Conn) (int, int, error) {
	if old, ok := c.(*compatConn); ok {
		return old.verifiedPeer()
	}
	sock, ok := c.(*net.UnixConn)
	if !ok {
		return 0, -1, ErrPeer
	}
	raw, err := sock.SyscallConn()
	if err != nil {
		return 0, -1, err
	}
	pid, fd := 0, -1
	err = raw.Control(func(handle uintptr) {
		u, e := unix.GetsockoptUcred(int(handle), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if e != nil || u.Pid <= 0 || u.Uid != uint32(os.Geteuid()) {
			return
		}
		f, e := unix.GetsockoptInt(int(handle), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
		if e == nil {
			pid, fd = int(u.Pid), f
		}
	})
	if err != nil || fd < 0 {
		if fd >= 0 {
			unix.Close(fd)
		}
		return 0, -1, ErrPeer
	}
	return pid, fd, nil
}

func serverMatches(c net.Conn, want int) bool {
	pid, fd, err := peer(c)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	return pid == want && live(fd)
}

func live(fd int) bool {
	n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
	return err == nil && n == 0
}

// RuntimePID finds the direct child of this daemon hosting the peer. Pin
// each link while walking, then recheck liveness. Orphans and detached
// services cannot inherit a caller merely by inheriting the socket address.
func RuntimePID(c net.Conn) (int, error) {
	pid, fd, err := peer(c)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	fds := []int{fd}
	for len(fds) <= 64 && pid > 1 && pid != os.Getpid() {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return 0, ErrPeer
		}
		fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if len(fields) < 2 {
			return 0, ErrPeer
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil || parent <= 0 {
			return 0, ErrPeer
		}
		if parent == os.Getpid() {
			for _, f := range fds {
				if !live(f) {
					return 0, ErrPeer
				}
			}
			return pid, nil
		}
		f, err := unix.PidfdOpen(parent, 0)
		if err != nil {
			return 0, ErrPeer
		}
		defer unix.Close(f)
		fds = append(fds, f)
		pid = parent
	}
	return 0, ErrPeer
}
