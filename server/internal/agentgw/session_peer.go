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

// PostControllerProjectPeer uses only this controller's loopback relay. The
// relay requires a node-specific authenticated data channel for this path.
func (r *Router) PostControllerProjectPeer(ctx context.Context, peer Node, user string, body []byte, headers map[string]string) (Response, error) {
	return r.postProjectRelay(ctx, peer, user, "/api/project-command", body, headers)
}

// PostProjectSourceCheck sends a controller-authorized check through its local
// relay. The relay endpoint requires an individually authenticated data channel.
func (r *Router) PostProjectSourceCheck(ctx context.Context, peer Node, user string, body []byte, headers map[string]string) (Response, error) {
	return r.postProjectRelay(ctx, peer, user, "/api/project-command/source-check", body, headers)
}

func (r *Router) postProjectRelay(ctx context.Context, peer Node, user, path string, body []byte, headers map[string]string) (Response, error) {
	if r == nil || (peer.Role != "worker" && peer.Role != "edge") || !controlsync.ValidRelayName(peer.Name) {
		return Response{}, errors.New("agentgw: verified project peer unavailable")
	}
	u, err := url.Parse(r.cfg.LocalBaseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "http" || net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		return Response{}, errors.New("agentgw: local controller unavailable")
	}
	client := *r.client
	client.CheckRedirect = rejectGrantRedirect
	local := &Router{client: &client}
	return local.forward(ctx, r.cfg.LocalBaseURL, user, "POST", "/relay/"+peer.Name+path, body, headers)
}

// PostProjectViaController uses only the configured primary controller route.
func (r *Router) PostProjectViaController(ctx context.Context, user string, body []byte, headers map[string]string) (Response, error) {
	return r.PostSessionLink(ctx, Node{Role: "controller"}, user, "/api/project-command/forward", body, headers)
}

// CheckProjectReceipt only consults the configured primary via authenticated
// HTTPS (or loopback in a local deployment).
func (r *Router) CheckProjectReceipt(ctx context.Context, user string, body []byte, headers map[string]string) (Response, error) {
	if r == nil {
		return Response{}, errors.New("agentgw: primary unavailable")
	}
	u, err := url.Parse(r.cfg.PrimaryURL)
	if err != nil {
		return Response{}, errors.New("agentgw: trusted controller unavailable")
	}
	ip := net.ParseIP(u.Hostname())
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && ip != nil && ip.IsLoopback())) {
		return Response{}, errors.New("agentgw: trusted controller unavailable")
	}
	return r.CheckPrimaryGrant(ctx, user, "/api/project-command/verify", body, headers)
}
