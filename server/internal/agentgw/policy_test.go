package agentgw

import "testing"

func TestPolicyReadAndCollaborationAllowEveryRole(t *testing.T) {
	for _, role := range []CallerRole{RoleChat, RoleWorker, RoleSchedule, RoleHeadless, RoleOperatorTTY} {
		for _, action := range []ActionKind{ActionRead, ActionSessionCreate, ActionSessionSend} {
			got := EvaluatePolicy(PolicyInput{Caller: CallerIdentity{Role: role}, Action: action})
			if got.Decision != DecisionAllow || got.ExitCode != 0 {
				t.Fatalf("role=%s action=%s: got %+v, want allow", role, action, got)
			}
		}
	}
}

func TestPolicyChatTwoTier(t *testing.T) {
	chat := CallerIdentity{Role: RoleChat}

	if got := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionTaskCreate}); got.Decision != DecisionAllow {
		t.Fatalf("chat L2 must self-manage: %+v", got)
	}
	if got := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionTaskCancel}); got.Decision != DecisionAllow {
		t.Fatalf("chat cancel idle task must self-manage: %+v", got)
	}
	if got := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionTaskCancel, TargetRunning: true}); got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
		t.Fatalf("chat cancel running task must escalate to L3: %+v", got)
	}
	if got := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionSessionDelete}); got.Decision != DecisionRequireApproval || got.ActionStatus != "pending_approval" || got.ExitCode != 12 {
		t.Fatalf("chat L3 must require approval: %+v", got)
	}
	if got := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionWorkflowPublish}); got.Decision != DecisionAllow {
		t.Fatalf("project-scope first publish is L2: %+v", got)
	}
}

func TestPolicyOperatorTTYAllowsAllLayers(t *testing.T) {
	op := CallerIdentity{Role: RoleOperatorTTY, NodeName: "home"}
	for _, action := range []ActionKind{
		ActionRead, ActionSessionSend, ActionTaskCreate,
		ActionTaskSkipNode, ActionTaskDelete, ActionSessionDelete,
		ActionWorkflowPublishGlobal, ActionScheduleDelete,
	} {
		if got := EvaluatePolicy(PolicyInput{Caller: op, Action: action, TargetRunning: true}); got.Decision != DecisionAllow || got.ExitCode != 0 {
			t.Fatalf("operator_tty %s must be allowed: %+v", action, got)
		}
	}
}

func TestPolicyChatCrossNodeCancelRequiresApproval(t *testing.T) {
	chat := CallerIdentity{Role: RoleChat, NodeName: "home"}
	got := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionTaskCancel, TargetNode: "pc-wsl"})
	if got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
		t.Fatalf("chat cross-node cancel must escalate to L3: %+v", got)
	}
	same := EvaluatePolicy(PolicyInput{Caller: chat, Action: ActionTaskCancel, TargetNode: "home"})
	if same.Decision != DecisionAllow {
		t.Fatalf("chat local non-running cancel must allow: %+v", same)
	}
}

func TestPolicyWorkerWarnConfirmAuditsOnlyWithReason(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, NodeName: "home", TaskID: "task_1", SessionKey: "sess_1"}

	got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_1"})
	if got.Decision != DecisionWarnConfirm || got.ExitCode != 10 || got.Code != "worker_confirm_required" || got.ActionStatus != "warn_confirm" {
		t.Fatalf("worker L2 without confirm must warn: %+v", got)
	}

	got = EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_1", Confirm: true, Reason: "   "})
	if got.Decision != DecisionWarnConfirm {
		t.Fatalf("confirm with blank/whitespace reason must still warn: %+v", got)
	}

	got = EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_1", Confirm: true, Reason: "within my task"})
	if got.Decision != DecisionAllow || !got.AuditRequired {
		t.Fatalf("worker L2 with confirm+reason must allow and audit: %+v", got)
	}
}

func TestPolicyWorkerCrossScopeAndNodeEscalateToL3(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, NodeName: "home", TaskID: "task_1", SessionKey: "sess_1"}

	// Cross-task L2 write (even with confirm+reason) must require L3 approval.
	if got := EvaluatePolicy(PolicyInput{
		Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_2", Confirm: true, Reason: "poke other",
	}); got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
		t.Fatalf("cross-task worker L2 must require approval: %+v", got)
	}
	// Cross-task L2-W must require L3 approval (not Router escalate).
	if got := EvaluatePolicy(PolicyInput{
		Caller: worker, Action: ActionTaskPause, TargetTaskID: "task_2",
	}); got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
		t.Fatalf("cross-task worker L2-W must require approval: %+v", got)
	}
	// Cross-node worker write must require L3 approval.
	if got := EvaluatePolicy(PolicyInput{
		Caller: worker, Action: ActionTaskMessage, TargetNode: "pc-wsl", TargetTaskID: "task_1", Confirm: true, Reason: "remote",
	}); got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
		t.Fatalf("cross-node worker write must require approval: %+v", got)
	}
	// Cross-session compact by worker must require L3 approval.
	if got := EvaluatePolicy(PolicyInput{
		Caller: worker, Action: ActionSessionCompact, TargetSessionKey: "sess_other", Confirm: true, Reason: "other",
	}); got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
		t.Fatalf("cross-session worker compact must require approval: %+v", got)
	}
}

func TestPolicyWorkerLowRiskAllowList(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, TaskID: "task_1"}
	for _, action := range []ActionKind{ActionWorkflowCreate, ActionWorkflowPatchApply, ActionSessionCompact} {
		got := EvaluatePolicy(PolicyInput{Caller: worker, Action: action})
		if got.Decision != DecisionWarnConfirm {
			t.Fatalf("%s must be worker low-risk L2: %+v", action, got)
		}
	}
	// Regular L2 outside the low-risk allow-list needs a human.
	if got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionSessionFork}); got.Decision != DecisionRequireApproval {
		t.Fatalf("worker non-low-risk L2 must require approval: %+v", got)
	}
}

func TestPolicyWorkerSchedulingWritesEscalate(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, NodeName: "home", TaskID: "task_1"}
	for _, action := range []ActionKind{
		ActionTaskRetryNode, ActionTaskSkipNode, ActionTaskCancelNode, ActionTaskPatchRunGraph, ActionTaskSpawn,
		ActionTaskPause, ActionTaskCancel, ActionTaskReopen, ActionTaskCreate,
	} {
		got := EvaluatePolicy(PolicyInput{Caller: worker, Action: action, TargetTaskID: "task_1"})
		if got.Decision != DecisionEscalateRouter || got.ExitCode != 11 || got.Code != "escalate_to_router_required" || got.ActionStatus != "escalated" {
			t.Fatalf("%s must escalate to router: %+v", action, got)
		}
	}
	if got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskDelete, TargetTaskID: "task_1"}); got.Decision != DecisionRequireApproval {
		t.Fatalf("worker L3 must require approval: %+v", got)
	}
}

func TestPolicyHeadlessScheduleAndUnknownFailClosed(t *testing.T) {
	for _, role := range []CallerRole{RoleHeadless, RoleSchedule, "", CallerRole("bogus")} {
		caller := CallerIdentity{Role: role, NodeName: "home"}
		if got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskCreate}); got.Decision != DecisionAllow {
			t.Fatalf("%q L2 create must be allowed: %+v", role, got)
		}
		if got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskCancel}); got.Decision != DecisionAllow {
			t.Fatalf("%q non-running L2 cancel must be allowed: %+v", role, got)
		}
		if got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskCancel, TargetRunning: true}); got.Decision != DecisionFailClosed || got.ExitCode != 13 {
			t.Fatalf("%q running cancel must fail closed: %+v", role, got)
		}
		if got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskSkipNode}); got.Decision != DecisionFailClosed || got.ExitCode != 13 {
			t.Fatalf("%q L2-W must fail closed: %+v", role, got)
		}
		got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskDelete})
		if got.Decision != DecisionFailClosed || got.ExitCode != 13 || got.Code != "headless_l3_denied" || got.ActionStatus != "fail_closed" {
			t.Fatalf("%q L3 must fail closed: %+v", role, got)
		}
	}
}
