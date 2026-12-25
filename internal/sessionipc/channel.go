// Package sessionipc connects a managed SDK process to its own MindFS daemon.
// The address is public routing information. Only the daemon resolves callers.
package sessionipc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const Env = "MINDFS_SESSION_CHANNEL"
const prefix = "@mindfs-cli-"

var ErrPeer = errors.New("unverified MindFS session peer")

// Client never uses a proxy, redirects, TCP fallback or a shared connection.
func Client(addr string) (*http.Client, error) {
	pidText, suffix, ok := strings.Cut(strings.TrimPrefix(addr, prefix), "-")
	pid, err := strconv.Atoi(pidText)
	if !strings.HasPrefix(addr, prefix) || !ok || suffix == "" || err != nil || pid < 1 {
		return nil, ErrPeer
	}
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", addr)
		if err != nil {
			return nil, err
		}
		if !serverMatches(c, pid) {
			c.Close()
			return nil, ErrPeer
		}
		return c, nil
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("session channel refused redirect") }}, nil
}
