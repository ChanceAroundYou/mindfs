package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

type approvalWiringRootProvider struct {
	root fs.RootInfo
}

func (p approvalWiringRootProvider) GetRoot(rootID string) (fs.RootInfo, error) {
	if rootID != p.root.ID {
		return fs.RootInfo{}, errors.New("root not found")
	}
	return p.root, nil
}

func (p approvalWiringRootProvider) ListRoots() []fs.RootInfo {
	return []fs.RootInfo{p.root}
}

func TestWireApprovalLedgerCreatesOnlyPendingAsks(t *testing.T) {
	ctx := context.Background()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("root-1", "root-1", t.TempDir())
	svc := kanban.NewService(approvalWiringRootProvider{root: root})
	if _, err := svc.TaskStoreForRoot(root.ID); err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	appCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: svc}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	handler := &api.HTTPHandler{AppContext: appCtx}
	wireApprovalLedger(appCtx, handler)
	if handler.ApprovalCreator == nil {
		t.Fatal("approval creator missing")
	}
	if _, err := os.Stat(filepath.Join(appCtx.AccountDir, "approvals", "action_approvals.db")); !os.IsNotExist(err) {
		t.Fatalf("legacy database opened: %v", err)
	}
	if svc.ApprovalCreator() == nil {
		t.Fatal("kanban approval creator not wired")
	}

	precondition := map[string]any{"revision": "rev-1"}
	id, err := handler.ApprovalCreator.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		OriginNode:    "home",
		OriginRootID:  "root-1",
		OriginTaskID:  "task-1",
		OriginSession: "session-1",
		CallerRole:    "router",
		CallerAgent:   "router",
		Reason:        "publish",
		TargetNode:    "home",
		TargetRootID:  "root-1",
		ActionKind:    "workflow.publish",
		Summary:       "publish workflow",
		Payload:       map[string]any{"workflow_id": "wf-1"},
		Precondition:  precondition,
		DecisionID:    "dec-1",
	})
	if err != nil {
		t.Fatalf("CreateTaskApproval: %v", err)
	}
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, nil)
	pending, err := lifecycle.GetTaskApproval(ctx, id)
	if err != nil {
		t.Fatalf("pending Get: %v", err)
	}
	if pending.ID != id || pending.DecisionID != "dec-1" || pending.ActionKind != "workflow.publish" {
		t.Fatalf("wrong approval: %+v", pending)
	}
	if pending.UserID != "acct-1" || pending.RootID != "root-1" || pending.TaskID != "task-1" ||
		pending.SessionKey != "session-1" || pending.CallerRole != "router" || pending.CallerAgent != "router" {
		t.Fatalf("mirrored ownership = %+v", pending)
	}
	if pending.ActionTarget["node_id"] != "home" || pending.ActionTarget["task_id"] != "task-1" {
		t.Fatalf("mirrored action target = %#v", pending.ActionTarget)
	}
	if pending.ExpiresAt == nil || !pending.ExpiresAt.After(pending.CreatedAt) {
		t.Fatal("expiry missing")
	}
	again, err := handler.ApprovalCreator.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		OriginNode:    "home",
		OriginRootID:  "root-1",
		OriginTaskID:  "task-1",
		OriginSession: "session-1",
		CallerRole:    "router",
		CallerAgent:   "router",
		Reason:        "publish",
		TargetNode:    "home",
		TargetRootID:  "root-1",
		ActionKind:    "workflow.publish",
		Summary:       "publish workflow",
		Payload:       map[string]any{"workflow_id": "wf-1"},
		Precondition:  precondition,
		DecisionID:    "dec-1",
	})
	if err != nil || again != id {
		t.Fatalf("replay = %q, %v; want %q", again, err, id)
	}
	if _, err := handler.ApprovalCreator.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		OriginNode: "home", OriginRootID: "root-1", OriginTaskID: "task-1",
		CallerRole: "router", TargetNode: "home", TargetRootID: "root-1",
		ActionKind: "workflow.publish", Summary: "different", DecisionID: "dec-1",
	}); !errors.Is(err, agentgw.ErrApprovalDecisionConflict) {
		t.Fatalf("conflicting replay err = %v, want ErrApprovalDecisionConflict", err)
	}
}
