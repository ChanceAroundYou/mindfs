//go:build !linux && !windows

package sessionipc

import (
	"context"
	"net"
)

const prefix = "unsupported"

func dialChannel(context.Context, string) (net.Conn, error) { return nil, ErrPeer }

func Listen() (net.Listener, error)    { return nil, ErrPeer }
func serverMatches(net.Conn, int) bool { return false }
func RuntimePID(net.Conn) (int, error) { return 0, ErrPeer }
