package agentgw

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/controlsync"
)

// defaultNodeCacheTTL bounds how long a fetched /api/nodes table is trusted.
const defaultNodeCacheTTL = 10 * time.Second

// RouterConfig configures a Router.
type RouterConfig struct {
	// PrimaryURL is the authoritative controller base URL. On a controller it
	// points at the local daemon; on workers and edges it is the controller.
	PrimaryURL string
	// CAFile optionally pins the controller's self-signed / internal CA.
	CAFile string
	// Nodes is the local node table. When nil the router fetches /api/nodes
	// from PrimaryURL (cached for NodesTTL). When the controller is local this
	// is the fast, authoritative source.
	Nodes func() []Node
	// Edge enables edge semantics for control-plane and relay calls.
	Edge bool
	// Mode reports the current control-sync mode for edge semantics. Nil means
	// online.
	Mode func() controlsync.Mode
	// LocalControlPlane serves control-plane requests from the edge's local
	// replica while offline or reconciling. Required for edge degradation.
	LocalControlPlane func(ctx context.Context, userID, method, path string, body []byte) (Response, error)
	// LocalNodeID/LocalNodeName are this daemon's own identity aliases. DoNode
	// resolves them before the node table: approval cards store the display name
	// (主控 / worker hostname), while the controller row in nodes.json can carry
	// a different name (home), so a table-only lookup rejects local targets.
	LocalNodeID   string
	LocalNodeName string
	// LocalBaseURL is the loopback base URL used to dispatch self-targets when
	// LocalControlPlane is unavailable (workers, which have no control replica).
	LocalBaseURL string
	// NodesTTL overrides the /api/nodes cache TTL (tests).
	NodesTTL time.Duration
	// HTTPClient overrides the outbound client (tests). When nil, a client is
	// built from CAFile with certificate verification enabled.
	HTTPClient *http.Client
}

// Router reaches the control plane and remote nodes. Outbound controller links
// always verify TLS; direct node links are optional and fall back to the relay.
type Router struct {
	cfg    RouterConfig
	client *http.Client

	mu       sync.Mutex
	cached   []Node
	cachedAt time.Time
}

// NewRouter validates cfg and builds the outbound client.
func NewRouter(cfg RouterConfig) (*Router, error) {
	if cfg.Nodes == nil && cfg.LocalControlPlane == nil && strings.TrimSpace(cfg.PrimaryURL) == "" {
		return nil, errors.New("agentgw: router needs a node source or primary URL")
	}
	client := cfg.HTTPClient
	if client == nil {
		var err error
		client, err = newRouterHTTPClient(cfg.CAFile)
		if err != nil {
			return nil, err
		}
	}
	if cfg.NodesTTL <= 0 {
		cfg.NodesTTL = defaultNodeCacheTTL
	}
	return &Router{cfg: cfg, client: client}, nil
}

// DoControlPlane issues a control-plane request. On a controller with a wired
// LocalControlPlane it serves in-process; on an edge it degrades to the local
// replica while offline (freezing writes during reconciliation) and forwards to
// the controller when online; on a worker it forwards to PrimaryURL.
func (r *Router) DoControlPlane(ctx context.Context, userID, method, path string, body []byte) (Response, error) {
	path = normalizePath(path)
	if r.cfg.Edge {
		mode := r.mode()
		if mode != controlsync.ModeOnline {
			if mode != controlsync.ModeOfflineLocal && isWriteMethod(method) {
				return Response{StatusCode: http.StatusConflict, Body: []byte(`{"error":"control plane frozen"}`)}, nil
			}
			if r.cfg.LocalControlPlane == nil {
				return Response{}, errors.New("agentgw: edge control plane offline with no local replica")
			}
			return r.cfg.LocalControlPlane(ctx, userID, method, path, body)
		}
	} else if r.cfg.LocalControlPlane != nil {
		return r.cfg.LocalControlPlane(ctx, userID, method, path, body)
	}
	return r.forward(ctx, r.cfg.PrimaryURL, userID, method, path, body, nil)
}

// DoNode issues a request to another node. A non-empty direct URL is tried
// first; a transport failure falls back to the mandatory relay URL. While an
// edge is offline, relay calls return 503 because the tunnel is down.
func (r *Router) DoNode(ctx context.Context, userID, targetNode, method, path string, body []byte) (Response, error) {
	return r.doNode(ctx, userID, targetNode, method, path, body, nil)
}

// DoNodeHeaders is DoNode with caller-supplied headers. Cross-node dispatch uses
// it to carry the node link token; a local (in-process) target ignores headers
// because it is already inside the trust boundary.
func (r *Router) DoNodeHeaders(ctx context.Context, userID, targetNode, method, path string, body []byte, headers map[string]string) (Response, error) {
	return r.doNode(ctx, userID, targetNode, method, path, body, headers)
}

func (r *Router) doNode(ctx context.Context, userID, targetNode, method, path string, body []byte, headers map[string]string) (Response, error) {
	path = normalizePath(path)

	// 本机目标不经节点表、也不受 edge 离线影响：数据本来就在本进程。
	if r.isLocalTarget(targetNode) {
		if r.cfg.LocalControlPlane != nil {
			return r.cfg.LocalControlPlane(ctx, userID, method, path, body)
		}
		if base := strings.TrimSpace(r.cfg.LocalBaseURL); base != "" {
			return r.forward(ctx, base, userID, method, path, body, headers)
		}
	}

	if r.cfg.Edge && r.mode() != controlsync.ModeOnline {
		return Response{StatusCode: http.StatusServiceUnavailable, Body: []byte(`{"error":"relay unavailable"}`)}, nil
	}

	node, ok := r.lookupNode(ctx, targetNode)
	if !ok {
		return Response{}, fmt.Errorf("agentgw: unknown node %q", targetNode)
	}

	var directErr error
	if strings.TrimSpace(node.URL) != "" {
		resp, err := r.forward(ctx, node.URL, userID, method, path, body, headers)
		if err == nil {
			return resp, nil
		}
		if isWriteMethod(method) {
			return Response{}, fmt.Errorf("agentgw: direct write outcome unknown: %w", err)
		}
		directErr = err
	}
	if strings.TrimSpace(node.RelayURL) == "" {
		if directErr != nil {
			return Response{}, fmt.Errorf("agentgw: node %q unreachable and has no relay: %w", targetNode, directErr)
		}
		return Response{}, fmt.Errorf("agentgw: node %q has no reachable URL", targetNode)
	}
	return r.forward(ctx, node.RelayURL, userID, method, path, body, headers)
}

func (r *Router) mode() controlsync.Mode {
	if r.cfg.Mode == nil {
		return controlsync.ModeOnline
	}
	return r.cfg.Mode()
}

func (r *Router) isLocalTarget(target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	return (r.cfg.LocalNodeID != "" && target == r.cfg.LocalNodeID) ||
		(r.cfg.LocalNodeName != "" && target == r.cfg.LocalNodeName)
}

func (r *Router) lookupNode(ctx context.Context, target string) (Node, bool) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Node{}, false
	}
	nodes, fromCache := r.nodes(ctx, false)
	for _, node := range nodes {
		if node.ID == target || node.Name == target {
			return node, true
		}
	}
	if fromCache {
		refreshed, _ := r.nodes(ctx, true)
		for _, node := range refreshed {
			if node.ID == target || node.Name == target {
				return node, true
			}
		}
	}
	return Node{}, false
}

// nodes returns the local node table when supplied. Otherwise it fetches
// /api/nodes from the controller, caching the result for NodesTTL and
// refreshing on a miss.
func (r *Router) nodes(ctx context.Context, forceRefresh bool) ([]Node, bool) {
	if r.cfg.Nodes != nil {
		return r.cfg.Nodes(), false
	}
	r.mu.Lock()
	cached := r.cached
	fresh := !forceRefresh && time.Since(r.cachedAt) < r.cfg.NodesTTL
	r.mu.Unlock()
	if fresh && cached != nil {
		return cached, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fetched, err := r.fetchNodes(ctx)
	if err != nil {
		return cached, false
	}
	r.mu.Lock()
	r.cached = fetched
	r.cachedAt = time.Now()
	r.mu.Unlock()
	return fetched, false
}

func (r *Router) fetchNodes(ctx context.Context) ([]Node, error) {
	resp, err := r.forward(ctx, r.cfg.PrimaryURL, "", http.MethodGet, "/api/nodes", nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agentgw: /api/nodes status %d", resp.StatusCode)
	}
	var rows []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		URL      string `json:"url"`
		RelayURL string `json:"relayUrl"`
		Role     string `json:"role"`
	}
	if err := json.Unmarshal(resp.Body, &rows); err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(rows))
	for _, row := range rows {
		out = append(out, Node{ID: row.ID, Name: row.Name, URL: row.URL, RelayURL: row.RelayURL, Role: row.Role})
	}
	return out, nil
}

func (r *Router) forward(ctx context.Context, base, userID, method, path string, body []byte, headers map[string]string) (Response, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return Response{}, errors.New("agentgw: empty base URL")
	}
	full := strings.TrimRight(base, "/") + normalizePath(path)
	u, err := url.Parse(full)
	if err != nil {
		return Response{}, fmt.Errorf("agentgw: bad URL %q: %w", full, err)
	}
	if userID != "" && u.Query().Get("user") == "" {
		q := u.Query()
		q.Set("user", userID)
		u.RawQuery = q.Encode()
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return Response{}, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		if value != "" {
			req.Header.Set(key, value)
		}
	}
	if key := requestID(ctx); key != "" && isWriteMethod(method) {
		req.Header.Set("X-MindFS-Request-ID", key)
	}
	client := *r.client
	if isWriteMethod(method) {
		client.CheckRedirect = rejectGrantRedirect
	}
	resp, err := client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return Response{}, err
	}
	return Response{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: data}, nil
}

func newRouterHTTPClient(caFile string) (*http.Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if strings.TrimSpace(caFile) != "" {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("agentgw: ca_file %q: %w", caFile, err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("agentgw: ca_file %q has no valid certificate", caFile)
		}
		tlsConfig.RootCAs = pool
	}
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: tlsConfig},
	}, nil
}

func normalizePath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "/"
	}
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}

func isWriteMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}
