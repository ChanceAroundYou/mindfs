package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// newMessageSenderTestHandler builds a minimal /api/sessions/{key}/messages
// handler backed by a real registry + manager for one project root.
func newMessageSenderTestHandler(t *testing.T) (*HTTPHandler, *chi.Mux, string, *session.Manager) {
	t.Helper()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	app := &AppContext{Dirs: registry, Prober: testProberWithAgents("claude")}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	h := &HTTPHandler{AppContext: app}
	router := chi.NewRouter()
	router.Post("/api/sessions/{key}/messages", h.handleSessionUserMessage)
	// 清理必须先把根摘出注册表，再让 t.TempDir 删目录：回合收尾跑在后台 goroutine 里，
	// WaitTurn 只等到广播 session.done 就返回，收尾（含 GetSessionManager 回查）还没走完。
	// 目录先没掉时，回查会判 root 不存在 → removeMissingRoot → 注册表 Save，而
	// fs.Registry.saveLocked 的 MkdirAll 把整棵临时目录连 registry.json 一起写回来，
	// 于是 /var/tmp 下每跑一次留下一个用例目录（实测本文件两个用例各累计数百个）。
	// 先摘根：后续回查直接拿到 root not found，注册表也没有可写的落点。
	// RemoveRoot 同时关 watcher 与 session 库，后台写入随之下沉。
	t.Cleanup(func() {
		if _, err := app.RemoveRoot(root.RootPath); err != nil {
			t.Logf("remove test root %s: %v", root.ID, err)
		}
	})
	return h, router, root.ID, manager
}

func doMessageRequest(router *chi.Mux, key, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/"+key+"/messages", strings.NewReader(body)))
	return rec
}

// Task 6: an agent-channel message (non-nil sender) must not pierce a
// task-bound session; it is redirected to `mindfs task message`. The human UI
// (nil sender) keeps its out-of-band behaviour.
func TestSessionMessageRejectsTaskSessionFromAgent(t *testing.T) {
	h, router, rootID, manager := newMessageSenderTestHandler(t)
	taskSession, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat, Agent: "claude", TaskID: "task_1",
	})
	if err != nil {
		t.Fatalf("Create task session: %v", err)
	}

	agentBody := `{"root_id":"` + rootID + `","message":"ping","sender":{"from_node":"home","from_session_key":"sess-1","from_agent":"antigravity","from_role":"chat","hop_depth":1}}`
	rec := doMessageRequest(router, taskSession.Key, agentBody)
	if rec.Code != http.StatusConflict {
		t.Fatalf("agent message to task session status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if got["code"] != "target_is_task_session" {
		t.Fatalf("code = %v, want target_is_task_session (%s)", got["code"], rec.Body.String())
	}
	if hint, _ := got["hint"].(string); !strings.Contains(hint, "mindfs task message") {
		t.Fatalf("hint = %v, want mindfs task message", got["hint"])
	}

	// Human UI (nil sender) into the same task session is not blocked by the
	// agent guard. The turn dispatches asynchronously; wait for it to settle so
	// TempDir cleanup does not race the turn's file writes.
	humanBody := `{"root_id":"` + rootID + `","message":"human note"}`
	human := doMessageRequest(router, taskSession.Key, humanBody)
	if human.Code == http.StatusConflict && strings.Contains(human.Body.String(), "target_is_task_session") {
		t.Fatalf("nil sender must not be rejected as target_is_task_session: %s", human.Body.String())
	}
	var humanBodyResp struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(human.Body.Bytes(), &humanBodyResp); err == nil && humanBodyResp.RequestID != "" {
		h.AppContext.GetSessionStreamHub().WaitTurn(context.Background(), rootID, taskSession.Key, humanBodyResp.RequestID, 2*time.Second)
	}
}

// Task 6: hop_depth = 5 (the default limit) is accepted; hop_depth = 6 is
// rejected with loop_limit_exceeded.
func TestSessionMessageEnforcesHopDepthLimit(t *testing.T) {
	h, router, rootID, manager := newMessageSenderTestHandler(t)
	chat, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatalf("Create chat: %v", err)
	}

	body := func(hop int) string {
		return `{"root_id":"` + rootID + `","message":"ping","sender":{"from_node":"home","from_session_key":"sess-1","from_agent":"antigravity","from_role":"chat","hop_depth":` + strconv.Itoa(hop) + `}}`
	}

	accepted := doMessageRequest(router, chat.Key, body(5))
	if accepted.Code != http.StatusAccepted {
		t.Fatalf("hop 5 status = %d, want 202 (%s)", accepted.Code, accepted.Body.String())
	}
	// The turn dispatches asynchronously; wait for it to settle before the test
	// returns so TempDir cleanup does not race the turn's file writes.
	var acceptedBody struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(accepted.Body.Bytes(), &acceptedBody); err == nil && acceptedBody.RequestID != "" {
		h.AppContext.GetSessionStreamHub().WaitTurn(context.Background(), rootID, chat.Key, acceptedBody.RequestID, 2*time.Second)
	}

	rejected := doMessageRequest(router, chat.Key, body(6))
	if rejected.Code != http.StatusConflict {
		t.Fatalf("hop 6 status = %d, want 409 (%s)", rejected.Code, rejected.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rejected.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (%s)", err, rejected.Body.String())
	}
	if got["code"] != "loop_limit_exceeded" {
		t.Fatalf("code = %v, want loop_limit_exceeded (%s)", got["code"], rejected.Body.String())
	}
	if got["hop_depth"] != float64(6) || got["max_hop_depth"] != float64(5) {
		t.Fatalf("hop_depth/max_hop_depth = %v/%v, want 6/5", got["hop_depth"], got["max_hop_depth"])
	}
}

// Task 6: the loopback gateway overwrites any client-supplied sender with the
// authoritative identity and forces hop_depth = inboundHop + 1, so a model
// cannot reset the hop counter.
func TestLocalAgentGatewayStampsAuthoritativeSenderAndIncrementsHop(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	token := reg.Issue(agentgw.CallerIdentity{
		UserID: "u1", NodeName: "home", RootID: "mindfs", SessionKey: "caller-sess",
		Role: agentgw.RoleChat, Agent: "antigravity",
	})
	reg.SetSessionInboundHop("caller-sess", 2)

	var gotBody []byte
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"queued":false}`))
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
		AppContext:      &AppContext{},
		LocalListenAddr: "127.0.0.1:7433",
		NodeName:        "home",
		CallerRegistry:  reg,
		AgentRouter:     router,
	}
	routes := h.Routes()

	// Client forges hop_depth=99 and a bogus sender; the gateway must ignore it.
	body := `{"root_id":"mindfs","message":"hi","sender":{"from_node":"forged","from_session_key":"forged","hop_depth":99,"reply_mode":"wait"}}`
	req := httptest.NewRequest(http.MethodPost, "/local/api/agent/sessions/target-key/messages?node=fn&root=mindfs", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
	req.Header.Set(callerTokenHeaderName, token)
	req.Header.Set(localHeaderName, localHeaderValue)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("gateway status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var forwarded struct {
		Sender *session.ExchangeSender `json:"sender"`
	}
	if err := json.Unmarshal(gotBody, &forwarded); err != nil {
		t.Fatalf("decode forwarded body %q: %v", string(gotBody), err)
	}
	if forwarded.Sender == nil {
		t.Fatalf("forwarded body has no sender: %s", string(gotBody))
	}
	s := forwarded.Sender
	if s.FromNode != "home" || s.FromSessionKey != "caller-sess" || s.FromAgent != "antigravity" || s.FromRole != "chat" {
		t.Fatalf("sender not stamped authoritatively: %+v", *s)
	}
	if s.HopDepth != 3 {
		t.Fatalf("hop_depth = %d, want 3 (inbound 2 + 1)", s.HopDepth)
	}
	if s.ReplyMode != "wait" {
		t.Fatalf("reply_mode = %q, want preserved wait", s.ReplyMode)
	}
}
