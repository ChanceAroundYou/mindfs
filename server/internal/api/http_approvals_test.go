package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
		Approvals: store,
		NodeName:  "home",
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
		{"local-write-header", map[string]string{localHeaderName: localHeaderValue}, "", http.StatusForbidden},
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

func TestApprovalDecideExecutionUnknownReturnsConflict(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hit := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hit:
		default:
			close(hit)
		}
		cancel()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := agentgw.OpenApprovalStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenApprovalStore: %v", err)
	}
	defer store.Close()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
		Nodes:      func() []agentgw.Node { return []agentgw.Node{{Name: "home", URL: srv.URL}} },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	store.SetRouter(router)
	a, err := store.Create(context.Background(), agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	h := &HTTPHandler{Approvals: store, NodeName: "home"}
	req := httptest.NewRequest(http.MethodPost, "/api/approvals/"+a.ID+"/decide", decisionBody(t, "approve", "")).WithContext(ctx)
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7433")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, withApprovalID(req, a.ID))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "approval_execution_unknown") {
		t.Fatalf("status = %d, body = %s; want 409 approval_execution_unknown", rec.Code, rec.Body.String())
	}
	select {
	case <-hit:
	default:
		t.Fatal("approval target was not called")
	}
	if changed, err := store.RecoverInterruptedExecutions(context.Background()); err != nil || changed != 1 {
		t.Fatalf("RecoverInterruptedExecutions = %d, %v; want 1, nil", changed, err)
	}
	got, err := store.Get(context.Background(), "", a.ID)
	if err != nil || got.Status != agentgw.ApprovalFailed || !strings.Contains(got.ExecutionError, "未知") {
		t.Fatalf("recovered approval = %+v, %v; want failed/unknown", got, err)
	}
}

// TestApprovalResponseShapesLocked 钉住 §3.1/§3.3 的响应形状：
//   - GET /api/approvals/{id} 返回裸 Approval；
//   - decide 成功带 execution.status；
//   - decide 的 CAS 冲突在 200 里返回 error/code/detail + approval.status=failed；
//   - 网关 decide 是 404 route_not_found。
func TestApprovalResponseShapesLocked(t *testing.T) {
	// detail: 裸 Approval
	h, store, _ := newApprovalTestHandler(t)
	a, err := store.Create(context.Background(), agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/approvals/"+a.ID, nil)
	req.Host = "127.0.0.1:7433"
	rec := httptest.NewRecorder()
	h.handleApprovalDetail(rec, withApprovalID(req, a.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d, want 200", rec.Code)
	}
	var bare agentgw.Approval
	if err := json.Unmarshal(rec.Body.Bytes(), &bare); err != nil {
		t.Fatalf("detail decode bare Approval: %v (body=%s)", err, rec.Body.String())
	}
	if bare.ID != a.ID {
		t.Fatalf("detail id = %q, want %q", bare.ID, a.ID)
	}

	// decide 成功带 execution.status
	req = httptest.NewRequest(http.MethodPost, "/api/approvals/"+a.ID+"/decide", decisionBody(t, "approve", ""))
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7433")
	rec = httptest.NewRecorder()
	h.handleApprovalDecide(rec, withApprovalID(req, a.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("decide status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var ok shapedDecideResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ok); err != nil {
		t.Fatalf("decide decode: %v", err)
	}
	if ok.Approval.Status != agentgw.ApprovalExecuted || ok.Execution == nil || ok.Execution.Status != 200 {
		t.Fatalf("decide response = %s, want executed + execution.status=200", rec.Body.String())
	}

	// CAS 冲突：unknown anchor → ErrPreconditionFailed，200 + error 体
	h2, store2, target2 := newApprovalTestHandler(t)
	ca, err := store2.Create(context.Background(), agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Precondition: map[string]any{"updated_at": "2026-01-01T00:00:00Z"},
		Payload:      map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create CAS: %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/approvals/"+ca.ID+"/decide", decisionBody(t, "approve", ""))
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7433")
	rec = httptest.NewRecorder()
	h2.handleApprovalDecide(rec, withApprovalID(req, ca.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("CAS decide status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var cas shapedDecideResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cas); err != nil {
		t.Fatalf("CAS decode: %v", err)
	}
	if cas.Error != "precondition_failed" || cas.Code != "precondition_failed" || cas.Detail == "" {
		t.Fatalf("CAS body = %s, want error/code/detail", rec.Body.String())
	}
	if cas.Approval.Status != agentgw.ApprovalFailed {
		t.Fatalf("CAS approval status = %q, want failed", cas.Approval.Status)
	}
	if len(target2.snapshot()) != 0 {
		t.Fatalf("target hit despite CAS failure: %v", target2.snapshot())
	}
}

type shapedDecideResponse struct {
	Approval  agentgw.Approval `json:"approval"`
	Execution *shapedExecution `json:"execution"`
	Error     string           `json:"error"`
	Code      string           `json:"code"`
	Detail    string           `json:"detail"`
}

type shapedExecution struct {
	Status int `json:"status"`
}

// TestApprovalErrorBodiesCarryCode 钉住 §4.1：审批错误响应必须带 code 字段
// （前端/CLI 按 code 判语义，不靠 error 文案）。
func TestApprovalErrorBodiesCarryCode(t *testing.T) {
	assertCode := func(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
		t.Helper()
		if rec.Code != wantStatus {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, wantStatus, rec.Body.String())
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
		}
		if body.Code != wantCode {
			t.Fatalf("code = %q, want %q (body=%s)", body.Code, wantCode, rec.Body.String())
		}
	}

	h, store, _ := newApprovalTestHandler(t)

	// 404 approval_not_found：不存在的 id。
	req := httptest.NewRequest(http.MethodGet, "/api/approvals/appr_missing", nil)
	req.Host = "127.0.0.1:7433"
	rec := httptest.NewRecorder()
	h.handleApprovalDetail(rec, withApprovalID(req, "appr_missing"))
	assertCode(t, rec, http.StatusNotFound, "approval_not_found")

	// 400 invalid_request：decision 非 approve|reject。
	a, err := store.Create(context.Background(), agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/approvals/"+a.ID+"/decide", decisionBody(t, "maybe", ""))
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7433")
	rec = httptest.NewRecorder()
	h.handleApprovalDecide(rec, withApprovalID(req, a.ID))
	assertCode(t, rec, http.StatusBadRequest, "invalid_request")

	// 网关 404 approval_not_found。
	srv, _ := newLocalAgentApprovalServer(t)
	resp, err := http.DefaultClient.Do(localAgentApprovalReq(t, srv, http.MethodGet, "/local/api/agent/approvals/appr_missing", nil))
	if err != nil {
		t.Fatalf("gateway do: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), `"code":"approval_not_found"`) {
		t.Fatalf("gateway status=%d body=%s, want 404 code=approval_not_found", resp.StatusCode, string(raw))
	}
}
