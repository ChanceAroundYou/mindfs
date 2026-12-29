package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func withChiSessionKey(ctx context.Context, key string) context.Context {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("key", key)
	return context.WithValue(ctx, chi.RouteCtxKey, rctx)
}

// newSessionCreateTestHandler builds a handler backed by a real registry + session
// manager, plus a prober that reports the given installed agents.
func newSessionCreateTestHandler(t *testing.T, agents ...string) (*HTTPHandler, string, *session.Manager) {
	t.Helper()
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
	app := &AppContext{Dirs: registry, Prober: testProberWithAgents(agents...)}
	manager, err := app.GetSessionManager(dir.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	return &HTTPHandler{AppContext: app}, dir.ID, manager
}

func decodeSessionCreateResponse(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode create response %q: %v", string(body), err)
	}
	return resp
}

// Task 5: POST /api/sessions persists a TypeChat session, returns 201 with the
// session shape, and broadcasts session.created. Missing root_id or an unknown
// agent is a 400.
func TestHTTPSessionCreateCreatesAndBroadcasts(t *testing.T) {
	h, rootID, manager := newSessionCreateTestHandler(t, "claude")
	hub := h.AppContext.GetSessionStreamHub()
	conn := dialHub(t, hub)

	body := `{"root_id":"` + rootID + `","agent":"claude","name":"agent-chat"}`
	req := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	rec := httptest.NewRecorder()
	h.handleSessionCreate(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}
	resp := decodeSessionCreateResponse(t, rec.Body.Bytes())
	key, _ := resp["session_key"].(string)
	if key == "" {
		t.Fatalf("missing session_key in %v", resp)
	}
	if resp["root_id"] != rootID || resp["agent"] != "claude" {
		t.Fatalf("unexpected create response = %v", resp)
	}

	created, err := manager.Get(context.Background(), key, 0)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if created.Type != session.TypeChat {
		t.Fatalf("persisted type = %q, want chat", created.Type)
	}
	if created.Name != "agent-chat" {
		t.Fatalf("persisted name = %q, want agent-chat", created.Name)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg WSResponse
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("expected session.created broadcast: %v", err)
	}
	if msg.Type != "session.created" {
		t.Fatalf("broadcast type = %q, want session.created", msg.Type)
	}

	// Missing root_id -> 400.
	bad := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(`{"agent":"claude"}`))
	bad.RemoteAddr = "127.0.0.1:50000"
	badRec := httptest.NewRecorder()
	h.handleSessionCreate(badRec, bad)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("missing root_id status = %d, want 400 (%s)", badRec.Code, badRec.Body.String())
	}

	// Unknown agent -> 400.
	badAgent := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(`{"root_id":"`+rootID+`","agent":"ghost"}`))
	badAgent.RemoteAddr = "127.0.0.1:50000"
	badAgentRec := httptest.NewRecorder()
	h.handleSessionCreate(badAgentRec, badAgent)
	if badAgentRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown agent status = %d, want 400 (%s)", badAgentRec.Code, badAgentRec.Body.String())
	}
}

type sessionMessagesResponse struct {
	RootID         string `json:"root_id"`
	SessionKey     string `json:"session_key"`
	TotalExchanges int    `json:"total_exchanges"`
	Truncated      bool   `json:"truncated"`
	Messages       []struct {
		Seq       int                     `json:"seq"`
		Role      string                  `json:"role"`
		Agent     string                  `json:"agent"`
		Sender    *session.ExchangeSender `json:"sender"`
		Text      string                  `json:"text"`
		Timestamp time.Time               `json:"timestamp"`
	} `json:"messages"`
}

// Task 5: GET /api/sessions/{key}/messages reads the authoritative block stream,
// honors tail + max_chars, marks truncation, and keeps the sender envelope.
func TestHTTPSessionMessagesTailAndCharCap(t *testing.T) {
	h, rootID, manager := newSessionCreateTestHandler(t, "claude")
	ctx := context.Background()
	sess, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// 20 user/assistant rounds; give the final user row a sender envelope so the
	// tail (last 5 exchanges) must preserve it.
	sender := &session.ExchangeSender{FromNode: "home", FromSessionKey: "sess-1", FromAgent: "antigravity", HopDepth: 1}
	for i := 0; i < 20; i++ {
		userText := strings.Repeat("u", 40) + "-round-" + strconv.Itoa(i)
		writeCtx := ctx
		if i == 19 {
			writeCtx = session.WithExchangeSender(ctx, sender)
		}
		if err := manager.AddExchangeForAgent(writeCtx, sess, "user", userText, "claude", "", "", ""); err != nil {
			t.Fatalf("AddExchange user %d: %v", i, err)
		}
		if err := manager.AddExchangeForAgent(ctx, sess, "assistant", strings.Repeat("a", 40), "claude", "", "", ""); err != nil {
			t.Fatalf("AddExchange assistant %d: %v", i, err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sess.Key+"/messages?root="+rootID+"&tail=5&max_chars=500", nil)
	rec := httptest.NewRecorder()
	h.handleSessionMessagesGet(rec, req.WithContext(withChiSessionKey(req.Context(), sess.Key)))
	if rec.Code != http.StatusOK {
		t.Fatalf("messages status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp sessionMessagesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if resp.TotalExchanges != 40 {
		t.Fatalf("total_exchanges = %d, want 40", resp.TotalExchanges)
	}
	if !resp.Truncated {
		t.Fatalf("expected truncated=true")
	}
	if len(resp.Messages) > 5 || len(resp.Messages) == 0 {
		t.Fatalf("messages len = %d, want 1..5", len(resp.Messages))
	}
	totalChars := 0
	sawSender := false
	for _, m := range resp.Messages {
		totalChars += len(m.Text)
		if m.Sender != nil {
			sawSender = true
			if m.Sender.FromNode != "home" || m.Sender.FromSessionKey != "sess-1" || m.Sender.HopDepth != 1 {
				t.Fatalf("sender round-trip = %+v", m.Sender)
			}
		}
	}
	if totalChars > 500 {
		t.Fatalf("total chars = %d, want <= 500", totalChars)
	}
	if !sawSender {
		t.Fatalf("expected sender envelope preserved in tail, got %+v", resp.Messages)
	}
}

// Task 5: unfiltered messages reflect the full authoritative block stream order.
func TestHTTPSessionMessagesDefaults(t *testing.T) {
	h, rootID, manager := newSessionCreateTestHandler(t, "claude")
	ctx := context.Background()
	sess, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, sess, "user", "hello", "claude", "", "", ""); err != nil {
		t.Fatalf("AddExchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, sess, "assistant", "hi there", "claude", "", "", ""); err != nil {
		t.Fatalf("AddExchange: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sess.Key+"/messages?root="+rootID, nil)
	rec := httptest.NewRecorder()
	h.handleSessionMessagesGet(rec, req.WithContext(withChiSessionKey(req.Context(), sess.Key)))
	if rec.Code != http.StatusOK {
		t.Fatalf("messages status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp sessionMessagesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.TotalExchanges != 2 || len(resp.Messages) != 2 {
		t.Fatalf("total/len = %d/%d, want 2/2", resp.TotalExchanges, len(resp.Messages))
	}
	if resp.Messages[0].Role != "user" || resp.Messages[1].Role != "assistant" {
		t.Fatalf("roles = %q,%q want user,assistant", resp.Messages[0].Role, resp.Messages[1].Role)
	}
	if resp.Messages[0].Text != "hello" || resp.Messages[1].Text != "hi there" {
		t.Fatalf("texts = %q,%q", resp.Messages[0].Text, resp.Messages[1].Text)
	}
	if resp.Messages[0].Agent != "claude" {
		t.Fatalf("agent = %q, want claude", resp.Messages[0].Agent)
	}
}

// A CLI tail read must not hydrate the rest of a legacy transcript on disk.
func TestHTTPSessionMessagesTailBackfillsOnlyRequestedExchanges(t *testing.T) {
	h, rootID, manager := newSessionCreateTestHandler(t, "claude")
	ctx := context.Background()
	sess, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"old", "earlier", "latest"} {
		if err := manager.AddExchangeForAgent(ctx, sess, "user", text, "claude", "", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sess.Key+"/messages?root="+rootID+"&tail=1", nil)
	rec := httptest.NewRecorder()
	h.handleSessionMessagesGet(rec, req.WithContext(withChiSessionKey(ctx, sess.Key)))
	var got sessionMessagesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || got.TotalExchanges != 3 || !got.Truncated || len(got.Messages) != 1 || got.Messages[0].Text != "latest" {
		t.Fatalf("tail response: %d %+v", rec.Code, got)
	}
	blocks, err := manager.ReadBlocks(ctx, sess.Key)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Seq != 3 {
		t.Fatalf("tail=1 caused %d blocks to be written", len(blocks))
	}
}
