//go:build !linux && !windows

package sessionipc

import "net"

func HasLogin() bool              { return false }
func CanMapLogin() bool           { return false }
func VerifiedLogin(net.Conn) bool { return false }
