package sessionipc

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// Older WSL kernels support pidfd_open but lack SO_PEERPIDFD. The client
// transfers a live handle for itself before HTTP. Match its kernel-reported
// PID to SO_PEERCRED. Never accept a bare PID from the wire.
func listenCompat() (net.Listener, error) {
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return nil, err
	}
	unix.Close(fd)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: fmt.Sprintf("%s%d-compat-%s", prefix, os.Getpid(), rand.Text()), Net: "unix"})
	if err != nil {
		return nil, err
	}
	return compatListener{l}, nil
}

func dialChannel(ctx context.Context, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", addr)
	if err != nil || !strings.Contains(addr, "-compat-") {
		return c, err
	}
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		c.Close()
		return nil, err
	}
	defer unix.Close(fd)
	sock := c.(*net.UnixConn)
	if _, _, err = sock.WriteMsgUnix([]byte{1}, unix.UnixRights(fd), nil); err != nil {
		c.Close()
		return nil, err
	}
	return &compatConn{UnixConn: sock, client: true}, nil
}

type compatListener struct{ *net.UnixListener }

func (l compatListener) Accept() (net.Conn, error) {
	c, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	return &compatConn{UnixConn: c, fd: -1}, nil
}

type compatConn struct {
	*net.UnixConn
	client bool
	once   sync.Once
	err    error
	mu     sync.Mutex
	fd     int
	closed bool
}

func (c *compatConn) Read(buf []byte) (int, error) {
	if !c.client {
		c.once.Do(func() { c.err = c.readHandle() })
		if c.err != nil {
			return 0, c.err
		}
	}
	return c.UnixConn.Read(buf)
}

func (c *compatConn) readHandle() error {
	var data [1]byte
	oob := make([]byte, unix.CmsgSpace(4))
	n, size, flags, _, err := c.ReadMsgUnix(data[:], oob)
	if err != nil {
		return err
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:size])
	if err != nil || len(msgs) != 1 {
		return ErrPeer
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(fds) != 1 || flags&unix.MSG_CTRUNC != 0 || n != 1 || data[0] != 1 || c.closed {
		for _, fd := range fds {
			unix.Close(fd)
		}
		return ErrPeer
	}
	c.fd = fds[0]
	return nil
}

func (c *compatConn) Close() error {
	c.mu.Lock()
	if !c.client && c.fd >= 0 {
		unix.Close(c.fd)
		c.fd = -1
	}
	c.closed = true
	c.mu.Unlock()
	return c.UnixConn.Close()
}

func (c *compatConn) verifiedPeer() (int, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, -1, ErrPeer
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, -1, err
	}
	var cred *unix.Ucred
	if raw.Control(func(fd uintptr) { cred, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }) != nil || cred == nil || cred.Pid <= 0 || cred.Uid != uint32(os.Geteuid()) {
		return 0, -1, ErrPeer
	}
	pid := int(cred.Pid)
	if c.client {
		fd, e := unix.PidfdOpen(pid, 0)
		return pid, fd, e
	}
	if c.fd < 0 {
		return 0, -1, ErrPeer
	}
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", c.fd))
	if err != nil || !strings.Contains(string(info), fmt.Sprintf("\nPid:\t%d\n", pid)) {
		return 0, -1, ErrPeer
	}
	fd, err := unix.FcntlInt(uintptr(c.fd), unix.F_DUPFD_CLOEXEC, 0)
	return pid, fd, err
}
