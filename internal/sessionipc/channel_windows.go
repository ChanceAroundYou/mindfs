package sessionipc

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const prefix = `\\.\pipe\mindfs-cli-`

func Listen() (net.Listener, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	// go-winio rejects remote clients at pipe creation.
	return winio.ListenPipe(fmt.Sprintf("%s%d-%s", prefix, os.Getpid(), rand.Text()), &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + u.User.Sid.String() + ")", InputBufferSize: 65536, OutputBufferSize: 65536})
}

func dialChannel(ctx context.Context, addr string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, addr)
}

func pipePeer(c net.Conn, client bool) (uint32, error) {
	pipe, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, ErrPeer
	}
	lookup := windows.GetNamedPipeClientProcessId
	if client {
		lookup = windows.GetNamedPipeServerProcessId
	}
	var pid uint32
	if err := lookup(windows.Handle(pipe.Fd()), &pid); err != nil || pid == 0 {
		return 0, ErrPeer
	}
	return pid, nil
}

func serverMatches(c net.Conn, want int) bool {
	pid, err := pipePeer(c, true)
	if err != nil || int(pid) != want {
		return false
	}
	h, err := openProcess(pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	return running(h)
}

func running(h windows.Handle) bool {
	state, err := windows.WaitForSingleObject(h, 0)
	return err == nil && state == uint32(windows.WAIT_TIMEOUT)
}

func openProcess(pid uint32) (windows.Handle, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return 0, err
	}
	var tok windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) == nil {
		defer tok.Close()
		u, e := tok.GetTokenUser()
		self, se := windows.GetCurrentProcessToken().GetTokenUser()
		if e == nil && se == nil && u.User.Sid.Equals(self.User.Sid) {
			return h, nil
		}
	}
	windows.CloseHandle(h)
	return 0, ErrPeer
}

func RuntimePID(c net.Conn) (int, error) {
	pid, err := pipePeer(c, false)
	if err != nil {
		return 0, err
	}
	// Holding all ancestors open prevents handle reuse during resolution.
	var handles []windows.Handle
	var created int64
	child := 0
	for len(handles) < 65 && pid != 0 {
		h, err := openProcess(pid)
		if err != nil {
			return 0, ErrPeer
		}
		defer windows.CloseHandle(h)
		handles = append(handles, h)
		var start, end, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &start, &end, &kernel, &user) != nil || created != 0 && created < start.Nanoseconds() {
			return 0, ErrPeer
		}
		created = start.Nanoseconds()
		if int(pid) == os.Getpid() {
			if child == 0 {
				return 0, ErrPeer
			}
			for _, held := range handles {
				if !running(held) {
					return 0, ErrPeer
				}
			}
			return child, nil
		}
		var info windows.PROCESS_BASIC_INFORMATION
		if windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil) != nil {
			return 0, ErrPeer
		}
		child = int(pid)
		pid = uint32(info.InheritedFromUniqueProcessId)
	}
	return 0, ErrPeer
}
