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

func TestPolicyOperatorTTYBehavesLikeChat(t *testing.T) {
	op := CallerIdentity{Role: RoleOperatorTTY}
	if got := EvaluatePolicy(PolicyInput{Caller: op, Action: ActionTaskDelete}); got.Decision != DecisionRequireApproval {
		t.Fatalf("operator tty L3 must require approval: %+v", got)
	}
}

func TestPolicyWorkerWarnConfirmAuditsOnlyWithReason(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, TaskID: "task_1", SessionKey: "sess_1"}

	got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage})
	if got.Decision != DecisionWarnConfirm || got.ExitCode != 10 || got.Code != "worker_confirm_required" || got.ActionStatus != "warn_confirm" {
		t.Fatalf("worker L2 without confirm must warn: %+v", got)
	}

	got = EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage, Confirm: true})
	if got.Decision != DecisionWarnConfirm {
		t.Fatalf("confirm without reason must still warn: %+v", got)
	}

	got = EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage, Confirm: true, Reason: "within my task"})
	if got.Decision != DecisionAllow || !got.AuditRequired {
		t.Fatalf("worker L2 with confirm+reason must allow and audit: %+v", got)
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
	worker := CallerIdentity{Role: RoleWorker, TaskID: "task_1"}
	for _, action := range []ActionKind{ActionTaskRetryNode, ActionTaskSkipNode, ActionTaskCancelNode, ActionTaskPatchRunGraph, ActionTaskSpawn} {
		got := EvaluatePolicy(PolicyInput{Caller: worker, Action: action})
		if got.Decision != DecisionEscalateRouter || got.ExitCode != 11 || got.Code != "escalate_to_router_required" || got.ActionStatus != "escalated" {
			t.Fatalf("%s must escalate to router: %+v", action, got)
		}
	}
	if got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskDelete}); got.Decision != DecisionRequireApproval {
		t.Fatalf("worker L3 must require approval: %+v", got)
	}
}

func TestPolicyHeadlessFailsClosed(t *testing.T) {
	for _, role := range []CallerRole{RoleHeadless, RoleSchedule} {
		headless := CallerIdentity{Role: role}
		if got := EvaluatePolicy(PolicyInput{Caller: headless, Action: ActionTaskCreate}); got.Decision != DecisionAllow {
			t.Fatalf("%s L2 must be allowed: %+v", role, got)
		}
		if got := EvaluatePolicy(PolicyInput{Caller: headless, Action: ActionTaskSkipNode}); got.Decision != DecisionFailClosed || got.ExitCode != 13 {
			t.Fatalf("%s L2-W must fail closed: %+v", role, got)
		}
		got := EvaluatePolicy(PolicyInput{Caller: headless, Action: ActionTaskDelete})
		if got.Decision != DecisionFailClosed || got.ExitCode != 13 || got.Code != "headless_l3_denied" || got.ActionStatus != "fail_closed" {
			t.Fatalf("%s L3 must fail closed: %+v", role, got)
		}
	}
}
