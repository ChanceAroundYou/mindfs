package agentgw

import (
	"context"
	"errors"
	"net"
	"net/url"

	"mindfs/server/internal/controlsync"
)

// SessionPeer resolves a display name or ID once. Never authorize an ambiguous alias.
func (r *Router) SessionPeer(ctx context.Context, target string) (Node, bool) {
	if r == nil || target == "" {
		return Node{}, false
	}
	rows, _ := r.nodes(ctx, false)
	var peer Node
	for _, n := range rows {
		if n.ID != target && n.Name != target {
			continue
		}
		if peer.ID != "" || n.ID == "" {
			return Node{}, false
		}
		peer = n
	}
	return peer, peer.ID != ""
}

// PostSessionLink keeps node credentials on the configured controller connection.
// Never send them to an address supplied by a node row. No write fallback.
func (r *Router) PostSessionLink(ctx context.Context, peer Node, user, path string, body []byte, headers map[string]string) (Response, error) {
	u, err := url.Parse(r.cfg.PrimaryURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return Response{}, errors.New("agentgw: trusted controller unavailable")
	}
	switch peer.Role {
	case "controller":
	case "worker", "edge":
		if !controlsync.ValidRelayName(peer.Name) {
			return Response{}, errors.New("agentgw: invalid relay name")
		}
		path = "/relay/" + peer.Name + path
	default:
		return Response{}, errors.New("agentgw: unsupported session peer")
	}
	return r.CheckPrimaryGrant(ctx, user, path, body, headers)
}
