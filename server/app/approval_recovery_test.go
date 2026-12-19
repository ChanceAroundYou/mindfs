package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

type recoveryApprovalTarget struct {
	mu    sync.Mutex
	calls int
}

func (t *recoveryApprovalTarget) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func setupApprovalRecoveryApp(t *testing.T) (*api.AppContext, *kanban.Service, fs.RootInfo) {
	t.Helper()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("root-1", "root-1", t.TempDir())
	svc := kanban.NewService(approvalWiringRootProvider{root: root})
	if _, err := svc.TaskStoreForRoot(root.ID); err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	appCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: svc}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	return appCtx, svc, root
}

func attachRecoveryRouter(t *testing.T, store *agentgw.ApprovalStore) *recoveryApprovalTarget {
	t.Helper()
	target := &recoveryApprovalTarget{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target.mu.Lock()
		target.calls++
		target.mu.Unlock()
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
	return target
}

func createWiredApproval(t *testing.T, ctx context.Context, h *api.HTTPHandler, decisionID string) string {
	t.Helper()
	id, err := h.ApprovalCreator.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Summary: "delete session", Payload: map[string]any{"session_key": "sess1"},
		DecisionID: decisionID,
	})
	if err != nil {
		t.Fatalf("CreateTaskApproval: %v", err)
	}
	return id
}

func approvePendingAndLegacy(t *testing.T, ctx context.Context, lifecycle *kanban.PendingAskApprovalLifecycle, store *agentgw.ApprovalStore, id string) {
	t.Helper()
	if _, err := lifecycle.DecideTaskApproval(ctx, id, kanban.PendingAskDecisionInput{
		Decision:  kanban.PendingAskDecisionApprove,
		ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1",
	}); err != nil {
		t.Fatalf("pending approve: %v", err)
	}
	if _, err := store.Decide(ctx, "acct-1", id, true, "ok", "browser"); err != nil {
		t.Fatalf("legacy decide: %v", err)
	}
}

func rewireApprovalLedger(t *testing.T, appCtx *api.AppContext, old *api.HTTPHandler) *api.HTTPHandler {
	t.Helper()
	if err := old.Approvals.Close(); err != nil {
		t.Fatalf("close old approval store: %v", err)
	}
	h := &api.HTTPHandler{AppContext: appCtx}
	wireApprovalLedger(appCtx, h)
	if h.Approvals == nil {
		t.Fatal("approval store not wired after restart")
	}
	return h
}

func TestWireApprovalLedgerRecoversExecutingPendingAskWithLegacyApproved(t *testing.T) {
	ctx := context.Background()
	appCtx, svc, _ := setupApprovalRecoveryApp(t)
	h := &api.HTTPHandler{AppContext: appCtx}
	wireApprovalLedger(appCtx, h)
	target := attachRecoveryRouter(t, h.Approvals)
	id := createWiredApproval(t, ctx, h, "decision-approved-crash")
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	approvePendingAndLegacy(t, ctx, lifecycle, h.Approvals, id)
	if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "acct-1", "test", ""); err != nil {
		t.Fatalf("pending claim: %v", err)
	}

	h2 := rewireApprovalLedger(t, appCtx, h)
	legacy, err := h2.Approvals.Get(ctx, "acct-1", id)
	if err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	if legacy.Status != agentgw.ApprovalFailed || !strings.Contains(legacy.ExecutionError, "未知") {
		t.Fatalf("legacy after recovery = %+v, want failed unknown", legacy)
	}
	recoveredLifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	pending, err := recoveredLifecycle.GetTaskApproval(ctx, id)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusExecutionUnknown {
		t.Fatalf("pending after recovery = %+v, want execution_unknown", pending)
	}
	if target.count() != 0 {
		t.Fatalf("target calls = %d, want 0", target.count())
	}
}

func TestWireApprovalLedgerReconcilesExecutedPendingAsk(t *testing.T) {
	ctx := context.Background()
	appCtx, svc, _ := setupApprovalRecoveryApp(t)
	h := &api.HTTPHandler{AppContext: appCtx}
	wireApprovalLedger(appCtx, h)
	target := attachRecoveryRouter(t, h.Approvals)
	id := createWiredApproval(t, ctx, h, "decision-executed-crash")
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	approvePendingAndLegacy(t, ctx, lifecycle, h.Approvals, id)
	if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "acct-1", "test", ""); err != nil {
		t.Fatalf("pending claim: %v", err)
	}
	executed, err := h.Approvals.ExecuteApproved(ctx, "acct-1", id)
	if err != nil || executed.Status != agentgw.ApprovalExecuted {
		t.Fatalf("legacy ExecuteApproved = %+v, %v", executed, err)
	}
	if target.count() != 1 {
		t.Fatalf("target calls = %d, want 1", target.count())
	}

	rewireApprovalLedger(t, appCtx, h)
	recoveredLifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	pending, err := recoveredLifecycle.GetTaskApproval(ctx, id)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.Status != kanban.PendingAskStatusExecuted || pending.ExecutionResult["ok"] != true {
		t.Fatalf("pending after recovery = %+v, want executed ok", pending)
	}
	if target.count() != 1 {
		t.Fatalf("target calls after recovery = %d, want still 1", target.count())
	}
}

func TestWireApprovalLedgerClosesLegacyApprovedBehindUnknownPendingAsk(t *testing.T) {
	ctx := context.Background()
	appCtx, svc, _ := setupApprovalRecoveryApp(t)
	h := &api.HTTPHandler{AppContext: appCtx}
	wireApprovalLedger(appCtx, h)
	target := attachRecoveryRouter(t, h.Approvals)
	id := createWiredApproval(t, ctx, h, "decision-unknown-crash")
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	approvePendingAndLegacy(t, ctx, lifecycle, h.Approvals, id)
	claimed, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "acct-1", "test", "claim-unknown")
	if err != nil {
		t.Fatalf("pending claim: %v", err)
	}
	if _, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, id, kanban.PendingAskExecutionUnknownInput{
		ClaimToken: claimed.ExecutionClaimToken, Reason: "server_restarted",
	}); err != nil {
		t.Fatalf("pending mark unknown: %v", err)
	}

	h2 := rewireApprovalLedger(t, appCtx, h)
	if _, err := h2.Approvals.Get(ctx, "acct-1", id); err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	attachRecoveryRouter(t, h2.Approvals)
	legacy, err := h2.Approvals.Get(ctx, "acct-1", id)
	if err != nil {
		t.Fatalf("legacy Get: %v", err)
	}
	if legacy.Status != agentgw.ApprovalFailed || !strings.Contains(legacy.ExecutionError, "未知") {
		t.Fatalf("legacy after unknown recovery = %+v, want failed unknown", legacy)
	}
	if _, err := h2.Approvals.ExecuteApproved(ctx, "acct-1", id); !errors.Is(err, agentgw.ErrApprovalAlreadyDecided) {
		t.Fatalf("replay ExecuteApproved err = %v, want already decided", err)
	}
	if target.count() != 0 {
		t.Fatalf("target calls = %d, want 0", target.count())
	}
}

func TestApprovalCreatorRollsBackLegacyWhenPendingMirrorFails(t *testing.T) {
	ctx := context.Background()
	appCtx, _, _ := setupApprovalRecoveryApp(t)
	h := &api.HTTPHandler{AppContext: appCtx}
	wireApprovalLedger(appCtx, h)

	_, err := h.ApprovalCreator.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		OriginNode: "home", OriginRootID: "missing-root", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, DecisionID: "decision-rollback",
	})
	if err == nil {
		t.Fatal("CreateTaskApproval succeeded with missing pending ask root")
	}
	approvals, err := h.Approvals.List(ctx, agentgw.ApprovalListOptions{})
	if err != nil {
		t.Fatalf("List approvals: %v", err)
	}
	if len(approvals) != 0 {
		t.Fatalf("legacy approvals left after failed mirror = %+v", approvals)
	}

	if _, err := h.ApprovalCreator.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		TargetNode: "home", TargetRootID: "root-1", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, DecisionID: "decision-rollback",
	}); err != nil {
		t.Fatalf("retry CreateTaskApproval: %v", err)
	}
}
