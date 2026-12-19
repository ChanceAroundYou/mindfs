package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

func setupPendingAskApprovalHTTP(t *testing.T) (*HTTPHandler, *agentgw.ApprovalStore, *kanban.Service, *kanban.PendingAskApprovalLifecycle, fs.RootInfo) {
	t.Helper()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("root-1", "root-1", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	if _, err := svc.TaskStoreForRoot(root.ID); err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	store, err := agentgw.OpenApprovalStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenApprovalStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.SetUserID("acct-1")
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	appCtx := &AppContext{Kanban: svc}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	h := &HTTPHandler{AppContext: appCtx, Approvals: store, NodeName: "home"}
	return h, store, svc, lifecycle, root
}

// browserApprovalDecideRequest 构造同源浏览器请求：不带 caller token 与本地 CLI
// 写头，确保走浏览器面而不是工具面，自批门禁照常生效。
func browserApprovalDecideRequest(t *testing.T, id, decision, note string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/approvals/"+id+"/decide", decisionBody(t, decision, note))
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7433")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return withApprovalID(req, id)
}

func mirrorApprovalToPendingAsk(t *testing.T, ctx context.Context, lifecycle *kanban.PendingAskApprovalLifecycle, id string, expires time.Time, payload map[string]any, userID string) {
	t.Helper()
	in := kanban.TaskApprovalRequest{
		UserID:       userID,
		OriginNode:   "home",
		OriginRootID: "root-1",
		OriginTaskID: "task-1",
		CallerRole:   "user",
		CallerAgent:  "cli",
		TargetNode:   "home",
		TargetRootID: "root-1",
		ActionKind:   "session.delete",
		Summary:      "delete session",
		Reason:       "cleanup",
		Payload:      payload,
		DecisionID:   "decision-" + id,
	}
	if _, err := lifecycle.CreateTaskApprovalWithID(ctx, in, id, &expires); err != nil {
		t.Fatalf("CreateTaskApprovalWithID: %v", err)
	}
}

func TestApprovalDecideSyncsPendingAskDecision(t *testing.T) {
	ctx := context.Background()
	h, store, _, lifecycle, _ := setupPendingAskApprovalHTTP(t)
	payload := map[string]any{"session_key": "sess1"}
	created, err := store.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: payload, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create approval: %v", err)
	}
	mirrorApprovalToPendingAsk(t, ctx, lifecycle, created.ID, created.ExpiresAt, payload, "acct-1")

	req := browserApprovalDecideRequest(t, created.ID, "reject", "no")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("decide status = %d, body=%s", rec.Code, rec.Body.String())
	}
	pending, err := lifecycle.GetTaskApproval(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetTaskApproval: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusRejected || pending.DecidedBy != kanban.PendingAskActorUser ||
		pending.DecidedUserID != "acct-1" || pending.DecisionNote != "no" {
		t.Fatalf("pending ask = %+v, want rejected by acct-1", pending)
	}
	legacy, err := store.Get(ctx, "acct-1", created.ID)
	if err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	if legacy.Status != agentgw.ApprovalRejected {
		t.Fatalf("legacy status = %s, want rejected", legacy.Status)
	}
}

func TestApprovalDecideRejectsUnauthorizedPendingAskOwner(t *testing.T) {
	ctx := context.Background()
	h, store, _, lifecycle, _ := setupPendingAskApprovalHTTP(t)
	payload := map[string]any{"session_key": "sess1"}
	created, err := store.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: payload, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create approval: %v", err)
	}
	mirrorApprovalToPendingAsk(t, ctx, lifecycle, created.ID, created.ExpiresAt, payload, "another-user")

	req := browserApprovalDecideRequest(t, created.ID, "reject", "no")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("decide status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["code"] != "approval_forbidden" {
		t.Fatalf("error code = %v, want approval_forbidden", body["code"])
	}
	legacy, err := store.Get(ctx, "acct-1", created.ID)
	if err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	if legacy.Status != agentgw.ApprovalPending {
		t.Fatalf("legacy status = %s, want pending (decision must not reach legacy)", legacy.Status)
	}
	pending, err := lifecycle.GetTaskApproval(ctx, created.ID)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusPending {
		t.Fatalf("pending status = %s, want pending", pending.Status)
	}
}

func TestApprovalDecideWithoutPendingAskFailsClosed(t *testing.T) {
	ctx := context.Background()
	h, store, _, _, _ := setupPendingAskApprovalHTTP(t)
	created, err := store.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create approval: %v", err)
	}
	req := browserApprovalDecideRequest(t, created.ID, "reject", "legacy")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("missing pending ask decide status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["code"] != "approval_pending_ask_missing" {
		t.Fatalf("code = %v, want approval_pending_ask_missing", body["code"])
	}
	legacy, err := store.Get(ctx, "acct-1", created.ID)
	if err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	if legacy.Status != agentgw.ApprovalPending {
		t.Fatalf("legacy status = %s, want pending", legacy.Status)
	}
}

func TestLocalApprovalCancelSyncsPendingAsk(t *testing.T) {
	for _, tc := range []struct {
		name       string
		askUserID  string
		wantStatus int
		wantState  string
	}{
		{name: "owner", askUserID: "acct-1", wantStatus: http.StatusOK, wantState: string(kanban.PendingAskStatusCancelled)},
		{name: "other owner remains pending", askUserID: "another-user", wantStatus: http.StatusForbidden, wantState: string(kanban.PendingAskStatusPending)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, store, _, lifecycle, _ := setupPendingAskApprovalHTTP(t)
			payload := map[string]any{"session_key": "sess1"}
			created, err := store.Create(ctx, agentgw.ApprovalRequest{
				OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
				TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
				Payload: payload, TTL: time.Hour,
			})
			if err != nil {
				t.Fatalf("Create approval: %v", err)
			}
			mirrorApprovalToPendingAsk(t, ctx, lifecycle, created.ID, created.ExpiresAt, payload, tc.askUserID)

			r := chi.NewRouter()
			h.registerLocalRoutes(r)
			srv := httptest.NewServer(r)
			t.Cleanup(srv.Close)
			req := localAgentApprovalReq(t, srv, http.MethodPost, "/local/api/agent/approvals/"+created.ID+"/cancel", nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("cancel: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("cancel status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			pending, err := lifecycle.GetTaskApproval(ctx, created.ID)
			if err != nil {
				t.Fatalf("pending Get: %v", err)
			}
			if string(pending.Status) != tc.wantState {
				t.Fatalf("pending status = %s, want %s", pending.Status, tc.wantState)
			}
			legacy, err := store.Get(ctx, "acct-1", created.ID)
			if err != nil {
				t.Fatalf("legacy Get: %v", err)
			}
			if tc.wantStatus == http.StatusOK && legacy.Status != agentgw.ApprovalCancelled {
				t.Fatalf("legacy status = %s, want cancelled", legacy.Status)
			}
			if tc.wantStatus == http.StatusForbidden && legacy.Status != agentgw.ApprovalPending {
				t.Fatalf("legacy status = %s, want pending", legacy.Status)
			}
		})
	}
}

func TestLocalApprovalCancelWithoutPendingAskFailsClosed(t *testing.T) {
	ctx := context.Background()
	h, store, _, _, _ := setupPendingAskApprovalHTTP(t)
	created, err := store.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create approval: %v", err)
	}
	r := chi.NewRouter()
	h.registerLocalRoutes(r)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	req := localAgentApprovalReq(t, srv, http.MethodPost, "/local/api/agent/approvals/"+created.ID+"/cancel", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("cancel status = %d, want conflict", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["code"] != "approval_pending_ask_missing" {
		t.Fatalf("code = %v, want approval_pending_ask_missing", body["code"])
	}
	legacy, err := store.Get(ctx, "acct-1", created.ID)
	if err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	if legacy.Status != agentgw.ApprovalPending {
		t.Fatalf("legacy status = %s, want pending", legacy.Status)
	}
}
