package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

func setupExecutablePendingAskApprovalHTTP(t *testing.T) (*HTTPHandler, *agentgw.ApprovalStore, *kanban.PendingAskApprovalLifecycle, *approvalTarget) {
	t.Helper()
	h, store, _, lifecycle, _ := setupPendingAskApprovalHTTP(t)
	target := &approvalTarget{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target.record(r.Method + " " + r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	router, err := agentgw.NewRouter(agentgw.RouterConfig{
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
		Nodes:      func() []agentgw.Node { return []agentgw.Node{{Name: "home", URL: srv.URL}} },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	store.SetRouter(router)
	return h, store, lifecycle, target
}

func createMirroredSessionDeleteApproval(t *testing.T, ctx context.Context, store *agentgw.ApprovalStore, lifecycle *kanban.PendingAskApprovalLifecycle, decisionID string) agentgw.Approval {
	t.Helper()
	payload := map[string]any{"session_key": "sess1"}
	created, err := store.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: payload, TTL: time.Hour, DecisionID: decisionID,
	})
	if err != nil {
		t.Fatalf("Create approval: %v", err)
	}
	mirrorApprovalToPendingAsk(t, ctx, lifecycle, created.ID, created.ExpiresAt, payload, "acct-1")
	return created
}

func TestApprovalDecideSyncsPendingAskExecutionSuccess(t *testing.T) {
	ctx := context.Background()
	h, store, lifecycle, target := setupExecutablePendingAskApprovalHTTP(t)
	created := createMirroredSessionDeleteApproval(t, ctx, store, lifecycle, "decision-exec-1")

	req := browserApprovalDecideRequest(t, created.ID, "approve", "go")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("decide status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if calls := target.snapshot(); len(calls) != 1 {
		t.Fatalf("target calls = %v, want one", calls)
	}
	legacy, err := store.Get(ctx, "acct-1", created.ID)
	if err != nil || legacy.Status != agentgw.ApprovalExecuted {
		t.Fatalf("legacy approval = %+v, %v", legacy, err)
	}
	pending, err := lifecycle.GetTaskApproval(ctx, created.ID)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusExecuted || pending.ExecutionResult["ok"] != true {
		t.Fatalf("pending after execution = %+v", pending)
	}

	replay := browserApprovalDecideRequest(t, created.ID, "approve", "again")
	replayRec := httptest.NewRecorder()
	h.handleApprovalDecide(replayRec, replay)
	if replayRec.Code != http.StatusConflict || !strings.Contains(replayRec.Body.String(), "approval_already_decided") {
		t.Fatalf("replay status = %d, body=%s", replayRec.Code, replayRec.Body.String())
	}
	if calls := target.snapshot(); len(calls) != 1 {
		t.Fatalf("target calls after replay = %v, want still one", calls)
	}
}

func TestApprovalDecideRejectsClaimedOrUnknownPendingAskBeforeExecution(t *testing.T) {
	for _, tc := range []struct {
		name        string
		markUnknown bool
		wantCode    string
	}{
		{name: "claimed", wantCode: "approval_already_decided"},
		{name: "unknown", markUnknown: true, wantCode: "approval_execution_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, store, lifecycle, target := setupExecutablePendingAskApprovalHTTP(t)
			created := createMirroredSessionDeleteApproval(t, ctx, store, lifecycle, "decision-"+tc.name)
			if _, err := lifecycle.DecideTaskApproval(ctx, created.ID, kanban.PendingAskDecisionInput{
				Decision:  kanban.PendingAskDecisionApprove,
				ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1",
			}); err != nil {
				t.Fatalf("pending approve: %v", err)
			}
			claimed, err := lifecycle.ClaimTaskApprovalExecution(ctx, created.ID, "acct-1", "test", "")
			if err != nil {
				t.Fatalf("pending claim: %v", err)
			}
			if tc.markUnknown {
				if _, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, created.ID, kanban.PendingAskExecutionUnknownInput{
					ClaimToken: claimed.ExecutionClaimToken, Reason: "server_restarted",
				}); err != nil {
					t.Fatalf("pending mark unknown: %v", err)
				}
			}

			req := browserApprovalDecideRequest(t, created.ID, "approve", "go")
			rec := httptest.NewRecorder()
			h.handleApprovalDecide(rec, req)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("decide status = %d, body=%s, want code %s", rec.Code, rec.Body.String(), tc.wantCode)
			}
			if calls := target.snapshot(); len(calls) != 0 {
				t.Fatalf("target calls = %v, want none", calls)
			}
			legacy, err := store.Get(ctx, "acct-1", created.ID)
			if err != nil || legacy.Status != agentgw.ApprovalPending {
				t.Fatalf("legacy approval = %+v, %v; want pending", legacy, err)
			}
		})
	}
}

func TestApprovalDecideMarksPendingAskUnknownOnExecutionInterruption(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, store, _, lifecycle, _ := setupPendingAskApprovalHTTP(t)

	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(cancel)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
		Nodes:      func() []agentgw.Node { return []agentgw.Node{{Name: "home", URL: srv.URL}} },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	store.SetRouter(router)
	created := createMirroredSessionDeleteApproval(t, context.Background(), store, lifecycle, "decision-interrupt")

	req := browserApprovalDecideRequest(t, created.ID, "approve", "go").WithContext(ctx)
	req = withApprovalID(req, created.ID)
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "approval_execution_unknown") {
		t.Fatalf("interrupted decide status = %d, body=%s", rec.Code, rec.Body.String())
	}
	pending, err := lifecycle.GetTaskApproval(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusExecutionUnknown || pending.ExecutionUnknownReason == "" {
		t.Fatalf("pending after interruption = %+v", pending)
	}
}

func TestApprovalDecideSyncsPendingAskExecutionFailure(t *testing.T) {
	ctx := context.Background()
	h, store, _, lifecycle, _ := setupPendingAskApprovalHTTP(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
		Nodes:      func() []agentgw.Node { return []agentgw.Node{{Name: "home", URL: srv.URL}} },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	store.SetRouter(router)
	created := createMirroredSessionDeleteApproval(t, ctx, store, lifecycle, "decision-failure")

	req := browserApprovalDecideRequest(t, created.ID, "approve", "go")
	rec := httptest.NewRecorder()
	h.handleApprovalDecide(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("failure decide status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	pending, err := lifecycle.GetTaskApproval(ctx, created.ID)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusFailed || pending.ExecutionError == "" {
		t.Fatalf("pending after target failure = %+v", pending)
	}
}
