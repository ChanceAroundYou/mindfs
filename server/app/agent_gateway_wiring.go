package app

import (
	"net"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

// newAgentRouter builds the per-account gateway router. Nodes come from the
// account's node table; the control-plane URL and edge mode come from the
// process-level wiring.
func (m *workspaceManager) newAgentRouter(ctx *api.AppContext) (*agentgw.Router, error) {
	cfg := agentgw.RouterConfig{
		PrimaryURL: strings.TrimSpace(m.shared.agentPrimaryURL),
		CAFile:     strings.TrimSpace(m.shared.agentCAFile),
		Edge:       m.role == nodeinfo.RoleEdge,
	}
	if ctx != nil && ctx.Nodes != nil {
		store := ctx.Nodes
		cfg.Nodes = func() []agentgw.Node {
			rows := store.List()
			out := make([]agentgw.Node, 0, len(rows))
			for _, row := range rows {
				out = append(out, agentgw.Node{ID: row.ID, Name: row.Name, URL: row.URL, RelayURL: row.RelayURL, Role: row.Role})
			}
			return out
		}
	}
	if m.controlSync != nil && m.controlSync.runtime != nil {
		modeController := m.controlSync.runtime.Mode()
		cfg.Mode = func() controlsync.Mode { return modeController.Mode() }
	}
	return agentgw.NewRouter(cfg)
}

// controlPlanePrimaryURL is the controller base URL the Agent gateway calls:
// control_sync primary, then relay primary, then the local loopback listener.
func controlPlanePrimaryURL(opts StartOptions, addr string) string {
	if opts.ControlSync != nil {
		if u := strings.TrimSpace(opts.ControlSync.PrimaryURL); u != "" {
			return u
		}
	}
	if opts.Relay != nil {
		if u := strings.TrimSpace(opts.Relay.PrimaryURL); u != "" {
			return u
		}
	}
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if strings.TrimSpace(host) == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "http"
	if opts.UseTLS {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// controlPlaneCAFile returns the CA the gateway should pin for controller
// links, preferring control_sync over relay.
func controlPlaneCAFile(opts StartOptions) string {
	if opts.ControlSync != nil {
		if ca := strings.TrimSpace(opts.ControlSync.CAFile); ca != "" {
			return ca
		}
	}
	if opts.Relay != nil {
		return strings.TrimSpace(opts.Relay.CAFile)
	}
	return ""
}
