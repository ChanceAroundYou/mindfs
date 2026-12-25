//go:build !linux

package sessionipc

import "net"

func Listen() (net.Listener, error)    { return nil, ErrPeer }
func serverMatches(net.Conn, int) bool { return false }
func RuntimePID(net.Conn) (int, error) { return 0, ErrPeer }
