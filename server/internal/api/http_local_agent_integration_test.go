package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

// Review Focus #1: Two concurrent sessions (chat + worker) running on a shared
// Codex/ACP OS process call the prefixed loopback gateway concurrently with
// distinct caller tokens -> zero cross-session identity bleed.
func TestLocalAgentGatewaySharedProcessConcurrentIsolation(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	appCtx := &AppContext{}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{
		NodeName:  "home",
		SkillsDir: "/opt/mindfs/skills",
		Registry:  reg,
	}, "u1")

	uc := &usecase.Service{Registry: appCtx}
	chatInstr := uc.UserAgentDeveloperInstructions("sess-chat", "mindfs", "")
	workerInstr := uc.UserAgentDeveloperInstructions("sess-worker", "mindfs", "task_160")
	chatTok := extractFlagToken(t, chatInstr)
	workerTok := extractFlagToken(t, workerInstr)

	h := &HTTPHandler{
		AppContext:      appCtx,
		LocalCLIToken:   "local-secret",
		LocalListenAddr: "127.0.0.1:7331",
		NodeName:        "home",
		NodeRole:        nodeinfo.RoleController,
		CallerRegistry:  reg,
	}
	srv := httptest.NewServer(StripDeployPrefix("/mindfs", h.Routes()))
	defer srv.Close()

	var wg sync.WaitGroup
	errCh := make(chan string, 32)
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			id := mustWhoami(srv.URL+"/mindfs/local/api/agent/whoami", "local-secret", chatTok, errCh)
			if id.SessionKey != "sess-chat" || id.Role != agentgw.RoleChat || id.TaskID != "" || id.UserID != "u1" {
				errCh <- "chat identity bleed: " + id.SessionKey + "/" + string(id.Role) + "/" + id.TaskID
			}
		}()
		go func() {
			defer wg.Done()
			id := mustWhoami(srv.URL+"/mindfs/local/api/agent/whoami", "local-secret", workerTok, errCh)
			if id.SessionKey != "sess-worker" || id.Role != agentgw.RoleWorker || id.TaskID != "task_160" || id.UserID != "u1" {
				errCh <- "worker identity bleed: " + id.SessionKey + "/" + string(id.Role) + "/" + id.TaskID
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

// Review Focus #2: Daemon restarts while long-lived Claude/Codex and ACP
// sessions are open -> stale tokens get explicit 401 caller_token_expired
// (never silently downgraded/elevated), and the next turn re-injects fresh
// valid tokens for both DeveloperInstructions and resumed ACP prompts.
func TestLocalAgentGatewayStaleTokenAfterRestartAndReinjection(t *testing.T) {
	// Daemon #1
	reg1 := agentgw.NewCallerRegistry()
	ctx1 := &AppContext{}
	ctx1.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home", Registry: reg1}, "u1")
	uc1 := &usecase.Service{Registry: ctx1}
	oldCodexTok := extractFlagToken(t, uc1.UserAgentDeveloperInstructions("codex-s1", "mindfs", "task_1"))

	mgr := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	acpSess := &session.Session{Key: "acp-s1"}
	oldACPPrompt := uc1.BuildPrompt(usecase.BuildPromptInput{
		Session:               acpSess,
		Manager:               mgr,
		Agent:                 "antigravity",
		Message:               "hello",
		IsInitial:             true,
		RuntimeInUserPrompt:   true,
		RuntimeTokenRefreshed: !uc1.HasLiveRuntimeToken(acpSess.Key, "mindfs", ""),
	})
	oldACPTok := extractFlagToken(t, oldACPPrompt)

	// Daemon #2 restarts with a fresh empty CallerRegistry.
	reg2 := agentgw.NewCallerRegistry()
	ctx2 := &AppContext{}
	ctx2.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home", Registry: reg2}, "u1")
	uc2 := &usecase.Service{Registry: ctx2}
	h2 := &HTTPHandler{
		AppContext:      ctx2,
		LocalCLIToken:   "local-secret-2",
		LocalListenAddr: "127.0.0.1:7331",
		NodeName:        "home",
		NodeRole:        nodeinfo.RoleController,
		CallerRegistry:  reg2,
	}
	routes2 := h2.Routes()

	for name, stale := range map[string]string{"codex": oldCodexTok, "acp": oldACPTok} {
		req := agentRequest(http.MethodGet, "/local/api/agent/whoami")
		req.Header.Set(localCLIHeaderName, "local-secret-2")
		req.Header.Set(callerTokenHeaderName, stale)
		req.Header.Set("X-MindFS-CLI-TTY", "1") // must NOT elevate stale token to operator_tty
		rec := httptest.NewRecorder()
		routes2.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "caller_token_expired") {
			t.Fatalf("%s stale token = %d %q, want 401 caller_token_expired", name, rec.Code, rec.Body.String())
		}
	}

	// Next turn on Daemon #2 re-injects fresh tokens for both Codex and resumed ACP.
	freshCodexTok := extractFlagToken(t, uc2.UserAgentDeveloperInstructions("codex-s1", "mindfs", "task_1"))
	freshACPPrompt := uc2.BuildPrompt(usecase.BuildPromptInput{
		Session:               acpSess,
		Manager:               mgr,
		Agent:                 "antigravity",
		Message:               "continue after restart",
		IsInitial:             false,
		RuntimeInUserPrompt:   true,
		RuntimeTokenRefreshed: !uc2.HasLiveRuntimeToken(acpSess.Key, "mindfs", ""),
	})
	freshACPTok := extractFlagToken(t, freshACPPrompt)

	for _, tc := range []struct {
		tok  string
		key  string
		role agentgw.CallerRole
	}{
		{freshCodexTok, "codex-s1", agentgw.RoleWorker},
		{freshACPTok, "acp-s1", agentgw.RoleChat},
	} {
		req := agentRequest(http.MethodGet, "/local/api/agent/whoami")
		req.Header.Set(localCLIHeaderName, "local-secret-2")
		req.Header.Set(callerTokenHeaderName, tc.tok)
		rec := httptest.NewRecorder()
		routes2.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("fresh %s status = %d %q", tc.key, rec.Code, rec.Body.String())
		}
		var got agentgw.CallerIdentity
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode %s: %v", tc.key, err)
		}
		if got.SessionKey != tc.key || got.Role != tc.role {
			t.Fatalf("fresh %s identity = %+v", tc.key, got)
		}
	}
}

// Role & security matrix: worker keeps external /api/nodes 403 while its local
// gateway forwards /local/api/agent/nodes to controller and /local/api/agent/roots?node=
// to remote nodes via relay fallback; loopback/Host/Sec-Fetch-Site guards reject bad requests.
func TestLocalAgentGatewaySecurityAndRoleIsolationMatrix(t *testing.T) {
	remoteRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/dirs" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"remote-proj","name":"remote-proj","root_path":"/srv/remote"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer remoteRelay.Close()

	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/nodes" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"home","name":"home","role":"controller"},{"id":"fn","name":"fn","url":"http://127.0.0.1:1","relayUrl":"` + remoteRelay.URL + `","role":"worker"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer controller.Close()

	router, err := agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: controller.URL})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	h := &HTTPHandler{
		AppContext:      &AppContext{Dirs: fs.NewRegistryAt(t.TempDir()+"/registry.json", "")},
		LocalCLIToken:   "worker-secret",
		LocalListenAddr: "127.0.0.1:7331",
		NodeName:        "pc-wsl",
		NodeRole:        nodeinfo.RoleWorker,
		CallerRegistry:  agentgw.NewCallerRegistry(),
		AgentRouter:     router,
	}
	routes := h.Routes()

	// 1) Worker external /api/nodes stays 403 (fail-closed control-plane isolation).
	extReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	extRec := httptest.NewRecorder()
	routes.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusForbidden {
		t.Fatalf("worker external /api/nodes = %d, want 403", extRec.Code)
	}

	// 2) Worker local gateway /local/api/agent/nodes reaches controller.
	nodesReq := agentRequest(http.MethodGet, "/local/api/agent/nodes")
	nodesReq.Header.Set(localCLIHeaderName, "worker-secret")
	nodesRec := httptest.NewRecorder()
	routes.ServeHTTP(nodesRec, nodesReq)
	if nodesRec.Code != http.StatusOK || !strings.Contains(nodesRec.Body.String(), `"fn"`) {
		t.Fatalf("worker /local/api/agent/nodes = %d %q", nodesRec.Code, nodesRec.Body.String())
	}

	// 3) Cross-node /local/api/agent/roots?node=fn falls back to relayUrl.
	rootsReq := agentRequest(http.MethodGet, "/local/api/agent/roots?node=fn")
	rootsReq.Header.Set(localCLIHeaderName, "worker-secret")
	rootsRec := httptest.NewRecorder()
	routes.ServeHTTP(rootsRec, rootsReq)
	if rootsRec.Code != http.StatusOK || !strings.Contains(rootsRec.Body.String(), `/srv/remote`) {
		t.Fatalf("cross-node roots?node=fn = %d %q", rootsRec.Code, rootsRec.Body.String())
	}

	// 4) Non-loopback RemoteAddr, DNS-rebinding Host, and cross-site write all return 403.
	badCases := []struct {
		name string
		req  *http.Request
	}{
		{
			name: "non-loopback remote",
			req: func() *http.Request {
				r := agentRequest(http.MethodGet, "/local/api/agent/whoami")
				r.RemoteAddr = "192.168.1.50:50000"
				r.Header.Set(localCLIHeaderName, "worker-secret")
				return r
			}(),
		},
		{
			name: "evil host DNS rebinding",
			req: func() *http.Request {
				r := agentRequest(http.MethodGet, "/local/api/agent/whoami")
				r.Host = "evil.example:7331"
				r.Header.Set(localCLIHeaderName, "worker-secret")
				return r
			}(),
		},
		{
			name: "cross-site write",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/local/api/agent/roots", strings.NewReader(`{"root":"/tmp"}`))
				r.RemoteAddr = "127.0.0.1:50000"
				r.Host = "127.0.0.1:7331"
				r.Header.Set(localCLIHeaderName, "worker-secret")
				r.Header.Set("X-MindFS-Local", "1")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Sec-Fetch-Site", "cross-site")
				return r
			}(),
		},
	}
	for _, tc := range badCases {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, tc.req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403 (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func extractFlagToken(t *testing.T, text string) string {
	t.Helper()
	const marker = "--caller-token "
	idx := strings.Index(text, marker)
	if idx < 0 {
		t.Fatalf("missing %q in %q", marker, text)
	}
	fields := strings.Fields(text[idx+len(marker):])
	if len(fields) == 0 {
		t.Fatalf("empty token after %q", marker)
	}
	return strings.TrimRight(fields[0], ".,;:`")
}

func mustWhoami(url, localTok, callerTok string, errCh chan<- string) agentgw.CallerIdentity {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		errCh <- err.Error()
		return agentgw.CallerIdentity{}
	}
	req.Header.Set(localCLIHeaderName, localTok)
	req.Header.Set(callerTokenHeaderName, callerTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		errCh <- err.Error()
		return agentgw.CallerIdentity{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		errCh <- "unexpected status " + resp.Status
		return agentgw.CallerIdentity{}
	}
	var id agentgw.CallerIdentity
	if err := json.NewDecoder(resp.Body).Decode(&id); err != nil {
		errCh <- err.Error()
		return agentgw.CallerIdentity{}
	}
	return id
}
