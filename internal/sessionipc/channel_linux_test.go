package sessionipc

import (
	"golang.org/x/sys/unix"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestCompatibilityPeerPinsConnectingProcess(t *testing.T) {
	l, err := listenLinux(true)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		conn, e := l.Accept()
		if e != nil {
			done <- e
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 1)
		if _, e = conn.Read(b); e != nil {
			done <- e
			return
		}
		pid, fd, e := peer(conn)
		if e == nil {
			defer unix.Close(fd)
		}
		if e != nil || pid != os.Getpid() || !live(fd) || b[0] != 'x' {
			done <- ErrPeer
			return
		}
		done <- nil
	}()
	client, err := Client(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := client.Transport.(*http.Transport).DialContext(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	bad, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	bad.Write([]byte("GET "))
	if _, err = c.Read(make([]byte, 1)); err == nil {
		t.Fatal("unverified connection accepted")
	}
}
