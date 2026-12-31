package mindfs

import (
	"context"
	"errors"
	"testing"
)

// A completed launch from an interrupted turn belongs to its original binding.
// A new revision must neither inherit its receipt nor repeat the launch.
func TestProjectDialogRecoveryChangedBinding(t *testing.T) {
	ctx := t.Context()
	var fx *lcDialogActionFixture
	var launch lcActionToolReply
	fx = newLCDialogActionFixture(t, "recover_revision_binding", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		launch, err = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "revision-graph"))
		if err != nil {
			return RouterAgentResult{}, err
		}
		return RouterAgentResult{}, errors.New("lost model reply")
	})
	fx.switchTaskToProject(t, "task-a")
	fx.registerPilot(t, "task-a", 2)
	msg := fx.postMessage(t, "before-binding-change", "启动工作并报告")
	fx.mustAuthorizeDialogAction(t, msg.ID, 0)
	old := fx.mainBinding(t)
	if _, err := fx.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || launch.RunID == "" {
		t.Fatalf("expected lost reply after launch: run=%q err=%v", launch.RunID, err)
	}
	newerRef := fx.ref
	newerRef.Revision++
	newer, err := fx.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: fx.rootID, Ref: newerRef, ContextKey: ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Revision != old.Revision+1 {
		t.Fatalf("new binding=%+v old=%+v", newer, old)
	}
	// Both a stale dispatcher and a new dispatcher may try reconciliation.
	for _, binding := range []ProjectContext{old, newer, newer} {
		if err := fx.svc.recoverDialogReplies(ctx, fx.store, binding); err != nil {
			t.Fatal(err)
		}
	}
	receipt, err := fx.store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(msg.ID))
	if err != nil || receipt.State != ProjectInboxConsumed || receipt.ProcessEvidence != "" || receipt.BindingVersion != old.Revision {
		t.Fatalf("old receipt changed: %+v err=%v", receipt, err)
	}
	var replies int
	if err := fx.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM router_reply_ledger WHERE message_id=?`, msg.ID).Scan(&replies); err != nil || replies != 0 {
		t.Fatalf("old replies=%d err=%v", replies, err)
	}
	runs, err := fx.store.ListRunflowsForTask(ctx, fx.tasks["task-a"])
	if err != nil || len(runs) != 1 || runs[0].ID != launch.RunID {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
	fx.agent.mu.Lock()
	calls := len(fx.agent.seen)
	fx.agent.mu.Unlock()
	if calls != 1 {
		t.Fatalf("model calls=%d want 1", calls)
	}
}
