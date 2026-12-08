package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
)

// approvalTarget 是跨节点执行的目标节点替身，记录被调用的方法+路径。
type approvalTarget struct {
	mu    sync.Mutex
	calls []string
}

func (a *approvalTarget) record(s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, s)
}

func (a *approvalTarget) snapshot() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.calls...)
}

// newApprovalTestHandler 组一个仅含审批账本与执行路由的 handler（不装全套中间件）。
func newApprovalTestHandler(t *testing.T) (*HTTPHandler, *agentgw.ApprovalStore, *approvalTarget) {
	t.Helper()
	target := &approvalTarget{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target.record(r.Method + " " + r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	store, err := agentgw.OpenApprovalStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenApprovalStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	router, err := agentgw.NewRouter(agentgw.RouterConfig{
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
		Nodes:      func() []agentgw.Node { return []agentgw.Node{{Name: "home", URL: srv.URL}} },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	store.SetRouter(router)

	h := &HTTPHandler{
		Approvals:     store,
		LocalCLIToken: "local-secret",
		NodeName:      "home",
	}
	return h, store, target
}

func withApprovalID(r *http.Request, id string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func decisionBody(t *testing.T, decision, note string) *bytes.Reader {
	t.Helper()
	b, err := json.Marshal(map[string]any{"decision": decision, "note": note})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return bytes.NewReader(b)
}

// TestApprovalDecideRejectsAgentAndCLITokens 钉住 Review Focus #5 的自批门禁：
// 工具面（agent 网关 / 本地 CLI）不得自我批准；跨站浏览器提交也拒绝；同源浏览器放行并执行。
func TestApprovalDecideRejectsAgentAndCLITokens(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		origin  string
		want    int
	}{
		{"caller-token", map[string]string{callerTokenHeaderName: "tok"}, "", http.StatusForbidden},
		{"local-cli-token", map[string]string{localCLIHeaderName: "local-secret"}, "", http.StatusForbidden},
		{"cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, "", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, store, target := newApprovalTestHandler(t)
			a, err := store.Create(context.Background(), agentgw.ApprovalRequest{
				OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
				Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/approvals/"+a.ID+"/decide", decisionBody(t, "approve", ""))
			req.Host = "127.0.0.1:7433"
			req.Header.Set("Content-Type", "application/json")
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			h.handleApprovalDecide(rec, withApprovalID(req, a.ID))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
			if len(target.snapshot()) != 0 {
				t.Fatalf("target hit on rejected decide: %v", target.snapshot())
			}
		})
	}

	// 同源浏览器：放行并执行。
	h, store, target := newApprovalTestHandler(t)
	a, err := store.Create(context.Background(), agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/approvals/"+a.ID+"/decide", decisionBody(t, "approve", ""))
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7433")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, withApprovalID(req, a.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if got := target.snapshot(); len(got) != 1 || got[0] != "DELETE /api/sessions/sess1" {
		t.Fatalf("target calls = %v, want one DELETE /api/sessions/sess1", got)
	}
	var resp struct {
		Approval agentgw.Approval `json:"approval"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Approval.Status != agentgw.ApprovalExecuted {
		t.Fatalf("status = %q, want executed", resp.Approval.Status)
	}
}

// TestApprovalStoreNotReadyReturns501 钉住未装配语义。
func TestApprovalStoreNotReadyReturns501(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodGet, "/api/approvals", nil)
	rec := httptest.NewRecorder()
	h.handleApprovalsList(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "approval_store_not_ready") {
		t.Fatalf("body = %s, want approval_store_not_ready", rec.Body.String())
	}
}