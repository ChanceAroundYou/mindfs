package app

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"mindfs/internal/deploy"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

// newAgentRouter builds the per-account gateway router.
//
// Role wiring:
//   - controller: authoritative local node table + in-process LocalControlPlane.
//   - edge: forwards control-plane to controller when online, degrades to the
//     local replica (LocalControlPlane) when offline-local, freezes writes (409)
//     during reconciliation, and returns 503 on relay calls when offline.
//   - worker: never relies on an empty local node table; fetches /api/nodes
//     from the controller PrimaryURL over HTTPS+CA.
func (m *workspaceManager) newAgentRouter(ctx *api.AppContext, localHandler *api.HTTPHandler) (*agentgw.Router, error) {
	var modeFn func() controlsync.Mode
	if m.controlSync != nil && m.controlSync.runtime != nil {
		modeController := m.controlSync.runtime.Mode()
		modeFn = func() controlsync.Mode { return modeController.Mode() }
	}
	return m.newAgentRouterWithMode(ctx, localHandler, modeFn)
}

func (m *workspaceManager) newAgentRouterWithMode(ctx *api.AppContext, localHandler *api.HTTPHandler, modeFn func() controlsync.Mode) (*agentgw.Router, error) {
	role := m.Role()
	caps := role.Capabilities()
	cfg := agentgw.RouterConfig{
		PrimaryURL: strings.TrimSpace(m.shared.agentPrimaryURL),
		CAFile:     strings.TrimSpace(m.shared.agentCAFile),
		Edge:       role == nodeinfo.RoleEdge,
		Mode:       modeFn,
	}
	// 审批卡存的是本机显示名（主控 / worker 主机名），节点表里主控行可能叫
	// home；先把本机身份认出来，本机动作才不会在 DoNode 处被 unknown node 挡死。
	if id, name := m.NodeIdentity(); strings.TrimSpace(id) != "" || strings.TrimSpace(name) != "" {
		cfg.LocalNodeID = strings.TrimSpace(id)
		cfg.LocalNodeName = strings.TrimSpace(name)
		cfg.LocalBaseURL = m.localLoopbackBase()
	}
	if caps.AuthoritativeControlPlane && ctx != nil && ctx.Nodes != nil {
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
	if (caps.AuthoritativeControlPlane || caps.MirrorsControlPlane) && localHandler != nil {
		cfg.LocalControlPlane = localControlPlaneDispatcher(localHandler)
	}
	return agentgw.NewRouter(cfg)
}

func localControlPlaneDispatcher(h *api.HTTPHandler) func(ctx context.Context, userID, method, path string, body []byte) (agentgw.Response, error) {
	var routes http.Handler
	return func(ctx context.Context, userID, method, path string, body []byte) (agentgw.Response, error) {
		if routes == nil {
			routes = h.Routes()
		}
		target := path
		if !strings.HasPrefix(target, "/") {
			target = "/" + target
		}
		if u, err := url.Parse(target); err == nil {
			if userID != "" && u.Query().Get("user") == "" {
				q := u.Query()
				q.Set("user", userID)
				u.RawQuery = q.Encode()
			}
			target = u.RequestURI()
		}
		var reader io.Reader
		if len(body) > 0 {
			reader = bytes.NewReader(body)
		}
		// Strip the caller's chi route context: this runs in-process, so the
		// outer request already carries a RouteCtxKey whose matched RoutePath
		// would leak into h.Routes() and 404 the inner path (chi skips routing
		// when a route context is present). replayLocalAgentRequest does the
		// same for the direct-replay paths.
		req, err := http.NewRequestWithContext(api.WithoutChiRouteContext(ctx), method, "http://127.0.0.1"+target, reader)
		if err != nil {
			return agentgw.Response{}, err
		}
		req.RemoteAddr = "127.0.0.1:0"
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := newLocalResponseCapture()
		routes.ServeHTTP(rec, req)
		return agentgw.Response{
			StatusCode: rec.statusCode(),
			Header:     rec.header.Clone(),
			Body:       rec.body.Bytes(),
		}, nil
	}
}

type localResponseCapture struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func newLocalResponseCapture() *localResponseCapture {
	return &localResponseCapture{header: make(http.Header)}
}

func (c *localResponseCapture) Header() http.Header         { return c.header }
func (c *localResponseCapture) WriteHeader(statusCode int)  { c.code = statusCode }
func (c *localResponseCapture) Write(p []byte) (int, error) { return c.body.Write(p) }
func (c *localResponseCapture) statusCode() int {
	if c.code == 0 {
		return http.StatusOK
	}
	return c.code
}

// localLoopbackBaseURL normalizes a daemon listen address into the loopback
// HTTP(S) base URL (including deployment path prefix) advertised to managed
// harnesses via MINDFS_ADDR.
func localLoopbackBaseURL(addr, prefix string, useTLS bool) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	normPrefix := ""
	if p := strings.Trim(strings.TrimSpace(prefix), "/"); p != "" {
		normPrefix = "/" + p
	}
	if strings.Contains(addr, "://") {
		u, err := url.Parse(addr)
		if err == nil && u.Host != "" {
			host := u.Hostname()
			port := u.Port()
			if host == "" || host == "0.0.0.0" || host == "::" {
				host = "127.0.0.1"
			}
			if port != "" {
				u.Host = net.JoinHostPort(host, port)
			} else {
				u.Host = host
			}
			cleanPath := strings.TrimRight(u.Path, "/")
			if cleanPath == "" && normPrefix != "" {
				u.Path = normPrefix
			} else {
				u.Path = cleanPath
			}
			return strings.TrimRight(u.String(), "/")
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if strings.TrimSpace(host) == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + normPrefix
}

// controlPlanePrimaryURL is the controller base URL the Agent gateway calls:
// control_sync primary, then relay primary, then the local loopback listener
// (with deploy prefix).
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
	return localLoopbackBaseURL(addr, deploy.NormalizedPrefix(), opts.UseTLS)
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
