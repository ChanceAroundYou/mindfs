package sessionipc

import (
	"net/http"
	"testing"
)

func TestWindowsChannelRoundTrip(t *testing.T) {
	l, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := Client(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := c.Transport.(*http.Transport).DialContext(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if _, err = RuntimePID(peer); err == nil {
		t.Fatal("server may not act as its own child")
	}
}
