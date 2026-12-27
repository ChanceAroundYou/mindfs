package app

import (
	"context"
	"testing"

	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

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

func TestWireApprovalLedgerInterruptedClaimNeverReplayed(t *testing.T) {
	app, svc, _ := setupApprovalRecoveryApp(t)
	h := &api.HTTPHandler{AppContext: app}
	wireApprovalLedger(app, h)
	ctx := context.Background()
	l := kanban.NewPendingAskApprovalLifecycle(svc, app.RuntimeUserID)
	id := createWiredApproval(t, ctx, h, "interrupt")
	if _, err := l.DecideTaskApproval(ctx, id, kanban.PendingAskDecisionInput{Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ClaimTaskApprovalExecution(ctx, id, "acct-1", "test", ""); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		wireApprovalLedger(app, h)
		ask, err := l.GetTaskApproval(ctx, id)
		if err != nil || ask.Status != kanban.PendingAskStatusExecutionUnknown {
			t.Fatalf("status=%s err=%v", ask.Status, err)
		}
		if _, err := l.ClaimTaskApprovalExecution(ctx, id, "acct-1", "retry", ""); err == nil {
			t.Fatal("reclaimed interrupted execution")
		}
	}
}

func TestWireApprovalLedgerDoesNotReplayGenericApproved(t *testing.T) {
	app, svc, _ := setupApprovalRecoveryApp(t)
	h := &api.HTTPHandler{AppContext: app}
	wireApprovalLedger(app, h)
	ctx := context.Background()
	l := kanban.NewPendingAskApprovalLifecycle(svc, app.RuntimeUserID)
	id := createWiredApproval(t, ctx, h, "approved-generic")
	if _, err := l.DecideTaskApproval(ctx, id, kanban.PendingAskDecisionInput{Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1"}); err != nil {
		t.Fatal(err)
	}
	wireApprovalLedger(app, h)
	ask, err := l.GetTaskApproval(ctx, id)
	if err != nil || ask.Status != kanban.PendingAskStatusApproved {
		t.Fatalf("generic card changed: %s %v", ask.Status, err)
	}
}
