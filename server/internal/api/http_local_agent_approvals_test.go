package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
)

// newLocalAgentApprovalServer 起一个只带 registerLocalRoutes 的回环服务，
// 用来验证 /local/api/agent/approvals* 的真实路由与守卫。
func newLocalAgentApprovalServer(t *testing.T) (*httptest.Server, *agentgw.ApprovalStore) {
	t.Helper()
	h, store, _ := newApprovalTestHandler(t)
	r := chi.NewRouter()
	h.registerLocalRoutes(r)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, store
}

func localAgentApprovalReq(t *testing.T, srv *httptest.Server, method, path string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set(localCLIHeaderName, "local-secret")
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete {
		req.Header.Set(localHeaderName, localHeaderValue)
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// TestApprovalDecideRouteNotExposedOnAgentGateway 钉住工具面不可自我批准：
// POST /local/api/agent/approvals/{id}/decide 必须是 404，即使带了合法 CLI 令牌。
func TestApprovalDecideRouteNotExposedOnAgentGateway(t *testing.T) {
	srv, store := newLocalAgentApprovalServer(t)
	a, err := store.Create(context.Background(), agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	req := localAgentApprovalReq(t, srv, http.MethodPost, "/local/api/agent/approvals/"+a.ID+"/decide", decisionBody(t, "approve", ""))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(raw), "route_not_found") {
		t.Fatalf("body = %s, want code route_not_found", string(raw))
	}
}

// TestApprovalWaitWakesOnDecideAndCaps20s 钉住长轮询语义：
//  1. 人一决定（reject）即刻唤醒 wait，无需等满单片；
//  2. 单片上限夹紧 ≤20s（?timeout=60s 也被夹到 20s）。
func TestApprovalWaitWakesOnDecideAndCaps20s(t *testing.T) {
	if got := approvalWaitSlice(60 * time.Second); got != 20*time.Second {
		t.Fatalf("approvalWaitSlice(60s) = %v, want 20s", got)
	}
	if got := approvalWaitSlice(0); got != 20*time.Second {
		t.Fatalf("approvalWaitSlice(0) = %v, want 20s", got)
	}
	if got := approvalWaitSlice(5 * time.Second); got != 5*time.Second {
		t.Fatalf("approvalWaitSlice(5s) = %v, want 5s", got)
	}

	srv, store := newLocalAgentApprovalServer(t)
	ctx := context.Background()
	a, err := store.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	type waitResp struct {
		Approval agentgw.Approval `json:"approval"`
		TimedOut bool             `json:"timed_out"`
	}
	done := make(chan waitResp, 1)
	go func() {
		req := localAgentApprovalReq(t, srv, http.MethodGet, "/local/api/agent/approvals/"+a.ID+"/wait?timeout=60s", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- waitResp{}
			return
		}
		defer resp.Body.Close()
		var wr waitResp
		_ = json.NewDecoder(resp.Body).Decode(&wr)
		done <- wr
	}()

	time.Sleep(150 * time.Millisecond)
	if _, err := store.Decide(ctx, "", a.ID, false, "deny", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}

	select {
	case wr := <-done:
		if wr.TimedOut {
			t.Fatalf("wait timed out, want wake on decide")
		}
		if wr.Approval.Status != agentgw.ApprovalRejected {
			t.Fatalf("status = %q, want rejected", wr.Approval.Status)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("wait did not wake after decide")
	}
}