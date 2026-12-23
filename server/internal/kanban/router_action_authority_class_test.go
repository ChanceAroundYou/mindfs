package kanban

import (
	"testing"

	"mindfs/server/internal/actionclass/classify"
)

func TestLCRouterActionAuthorityMapsSharedClassification(t *testing.T) {
	all := []RouterActionKind{
		RouterActionSay, RouterActionRunWorkflow, RouterActionMessageAgent, RouterActionAskUser,
		RouterActionSilent, RouterActionAnswerWaiting, RouterActionComplete, RouterActionRetryNode,
		RouterActionNotifyUser, RouterActionResumeRun, RouterActionPauseTask, RouterActionEscalate,
		RouterActionCancelNode, RouterActionInterruptNode, RouterActionSendToNode,
		RouterActionSetNodeModel, RouterActionSkipNode, RouterActionSetNodeSession, RouterActionPatchRun,
		RouterActionSaveWorkflow, RouterActionRequestWorkflowSave, RouterActionFinishWorktree,
		RouterActionSessionMaintenance, RouterActionRepointSession, RouterActionCancelRun,
		RouterActionRestoreNode, RouterActionReconcileNodeState, RouterActionRecordAcceptance,
		RouterActionCreateApproval, RouterActionWithdrawComment, RouterActionArchiveTask,
		RouterActionUnarchiveTask, RouterActionRenameTask,
	}
	for _, kind := range all {
		action := RouterAction{Kind: kind}
		mapped, flags, ok := routerActionClass(action)
		if !ok {
			t.Fatalf("router action %s has no shared actionclass mapping", kind)
		}
		if _, ok := classify.Classify(mapped, flags); !ok {
			t.Fatalf("router action %s mapped to unknown action %s", kind, mapped)
		}
		if RouterActionNeedsApproval(action) {
			t.Fatalf("ordinary router action %s unexpectedly requires approval", kind)
		}
	}

	protected := []RouterAction{
		{Kind: RouterActionSessionMaintenance, MaintenanceAction: "rescue"},
		{Kind: RouterActionSessionMaintenance, MaintenanceAction: "restore"},
		{Kind: RouterActionSessionMaintenance, MaintenanceAction: "purge_empty"},
		{Kind: RouterActionFinishWorktree, FinishMode: "teardown"},
	}
	for _, action := range protected {
		if !RouterActionNeedsApproval(action) {
			t.Fatalf("protected router action %+v must require approval", action)
		}
	}
	if RouterActionNeedsApproval(RouterAction{Kind: RouterActionFinishWorktree, FinishMode: "begin"}) {
		t.Fatal("finish_worktree begin must not require approval")
	}
	if !RouterActionNeedsApproval(RouterAction{Kind: RouterActionKind("unknown")}) {
		t.Fatal("unknown router action must fail closed to approval")
	}
}

func TestLCRouterActionApprovalKindAlignedWithClassification(t *testing.T) {
	cases := []struct {
		action RouterAction
		want   string
	}{
		{RouterAction{Kind: RouterActionSessionMaintenance, MaintenanceAction: "rescue"}, "session.maintenance.rescue"},
		{RouterAction{Kind: RouterActionSessionMaintenance, MaintenanceAction: "restore"}, "session.maintenance.restore"},
		{RouterAction{Kind: RouterActionSessionMaintenance, MaintenanceAction: "purge_empty"}, "session.maintenance.purge_empty"},
		{RouterAction{Kind: RouterActionFinishWorktree, FinishMode: "teardown"}, "task.worktree.teardown"},
	}
	for _, tc := range cases {
		if got := routerActionApprovalKind(tc.action); got != tc.want {
			t.Fatalf("approval kind for %+v = %q; want %q", tc.action, got, tc.want)
		}
		if !RouterActionNeedsApproval(tc.action) {
			t.Fatalf("approval kind %q without needs-approval classification", tc.want)
		}
	}
}
