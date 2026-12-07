package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// Task 5: the agent gateway session routes dispatch locally (in-process) when no
// --node is given and through AgentRouter.DoNode when ?node=<remote>.
func TestLocalAgentGatewaySessionRoutesLocalAndRemote(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistryAt(parent+"/registry.json", "")
	projectPath := parent + "/project"
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	dir, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	app := &AppContext{Dirs: registry, Prober: testProberWithAgents("claude")}
	manager, err := app.GetSessionManager(dir.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	ctx := context.Background()
	sess, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, sess, "user", "hello", "claude", "", "", ""); err != nil {
		t.Fatalf("AddExchange: %v", err)
	}

	// Remote node served through a relay-like HTTP endpoint that echoes a
	// distinctive session list. The router targets it via node.RelayURL.
	var gotRemotePath string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRemotePath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"key":"remote-sess"}]`))
	}))
	defer remote.Close()

	nodes := func() []agentgw.Node {
		return []agentgw.Node{{ID: "fn", Name: "fn", RelayURL: remote.URL, Role: "worker"}}
	}
	router, err := agentgw.NewRouter(agentgw.RouterConfig{Nodes: nodes})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	h := &HTTPHandler{
		AppContext:      app,
		LocalCLIToken:   "local-secret",
		LocalListenAddr: "127.0.0.1:7331",
		NodeName:        "home",
		CallerRegistry:  agentgw.NewCallerRegistry(),
		AgentRouter:     router,
	}
	routes := h.Routes()

	// Local: no ?node -> in-process dispatch to GET /api/sessions.
	localReq := httptest.NewRequest(http.MethodGet, "/local/api/agent/sessions?root="+dir.ID, nil)
	localReq.RemoteAddr = "127.0.0.1:50000"
	localReq.Host = "127.0.0.1:7331"
	localReq.Header.Set(localCLIHeaderName, "local-secret")
	localRec := httptest.NewRecorder()
	routes.ServeHTTP(localRec, localReq)
	if localRec.Code != http.StatusOK {
		t.Fatalf("local sessions status = %d, body = %s", localRec.Code, localRec.Body.String())
	}
	if !containsKey(localRec.Body.Bytes(), sess.Key) {
		t.Fatalf("local sessions body missing %q: %s", sess.Key, localRec.Body.String())
	}

	// Remote: ?node=fn -> AgentRouter.DoNode reaches the relay endpoint.
	remReq := httptest.NewRequest(http.MethodGet, "/local/api/agent/sessions?root="+dir.ID+"&node=fn", nil)
	remReq.RemoteAddr = "127.0.0.1:50000"
	remReq.Host = "127.0.0.1:7331"
	remReq.Header.Set(localCLIHeaderName, "local-secret")
	remRec := httptest.NewRecorder()
	routes.ServeHTTP(remRec, remReq)
	if remRec.Code != http.StatusOK {
		t.Fatalf("remote sessions status = %d, body = %s", remRec.Code, remRec.Body.String())
	}
	if gotRemotePath != "/api/sessions" {
		t.Fatalf("remote path = %q, want /api/sessions", gotRemotePath)
	}
	if !containsKey(remRec.Body.Bytes(), "remote-sess") {
		t.Fatalf("remote sessions body = %s", remRec.Body.String())
	}
}

// containsKey reports whether the response body carries a session with the given
// key. The real /api/sessions endpoint returns a JSONList object
// ({"items":[...],...}); the remote stub returns a bare array. Accept both.
func containsKey(body []byte, key string) bool {
	var items []map[string]any
	if err := json.Unmarshal(body, &items); err != nil {
		var list struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return false
		}
		items = list.Items
	}
	for _, item := range items {
		if k, _ := item["key"].(string); k == key {
			return true
		}
	}
	return false
}
