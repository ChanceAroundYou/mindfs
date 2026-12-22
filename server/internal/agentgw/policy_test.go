package agentgw

import "testing"

func TestPolicyReadAndCollaborationAllowEveryRole(t *testing.T) {
	for _, role := range []CallerRole{RoleChat, RoleWorker, RoleSchedule, RoleLocalCLI, RoleOperator} {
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

func TestPolicyAuthenticatedOperatorAllowsAllLayers(t *testing.T) {
	op := CallerIdentity{Role: RoleOperator, NodeName: "home"}
	for _, action := range []ActionKind{
		ActionRead, ActionSessionSend, ActionTaskCreate,
		ActionTaskSkipNode, ActionTaskDelete, ActionSessionDelete,
		ActionWorkflowPublishGlobal, ActionScheduleDelete,
	} {
		if got := EvaluatePolicy(PolicyInput{Caller: op, Action: action, TargetRunning: true}); got.Decision != DecisionAllow || got.ExitCode != 0 {
			t.Fatalf("operator %s must be allowed: %+v", action, got)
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

// 用户裁定（2026-12-12）：worker 彻底免审批。worker 的任何变更操作都直接放行，
// 不再落审批卡、不再要求 --confirm/--reason、不再升级 router；保留审计标记。
func TestPolicyWorkerFullyAllowed(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, NodeName: "home", TaskID: "task_1", SessionKey: "sess_1"}

	// L2 低风险（任务内）无需 --confirm/--reason 直接放行，但仍留审计。
	if got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_1"}); got.Decision != DecisionAllow || !got.AuditRequired {
		t.Fatalf("worker L2 must be allowed and audited without confirm: %+v", got)
	}
	// 跨任务 / 跨节点 / 跨会话 / L2-W 调度 / L3：worker 一律放行并审计。
	inputs := []PolicyInput{
		{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_2"},
		{Caller: worker, Action: ActionTaskMutation, TargetTaskID: "task_2"},
		{Caller: worker, Action: ActionTaskMessage, TargetNode: "pc-wsl", TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionSessionCompact, TargetSessionKey: "sess_other"},
		{Caller: worker, Action: ActionSessionFork},
		{Caller: worker, Action: ActionWorkflowCreate},
		{Caller: worker, Action: ActionWorkflowPatchApply},
		{Caller: worker, Action: ActionTaskRetryNode, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskSkipNode, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskCancelNode, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskPatchRunGraph, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskSpawn, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskCancel, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskReopen, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskCreate, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskDelete, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionWorkflowPublishGlobal},
		{Caller: worker, Action: ActionWorkflowPublishOverwrite},
		{Caller: worker, Action: ActionSessionDelete},
	}
	for _, in := range inputs {
		if got := EvaluatePolicy(in); got.Decision != DecisionAllow || !got.AuditRequired {
			t.Fatalf("worker %s must be allowed and audited: %+v", in.Action, got)
		}
	}
}

// 用户裁定（2026-12-12）：headless / schedule / 未知角色的 L2-W 调度硬拒绝
// （headless_l2w_denied）一并去掉，调度操作放行；L3 仍 fail-closed。
func TestPolicyUnverifiedSchedulingAllowedL3FailClosed(t *testing.T) {
	for _, role := range []CallerRole{RoleLocalCLI, RoleSchedule, "", CallerRole("bogus")} {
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
		if got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskSkipNode}); got.Decision != DecisionAllow {
			t.Fatalf("%q L2-W scheduling must now be allowed: %+v", role, got)
		}
		got := EvaluatePolicy(PolicyInput{Caller: caller, Action: ActionTaskDelete})
		if got.Decision != DecisionFailClosed || got.ExitCode != 13 || got.Code != "operator_identity_required" || got.ActionStatus != "fail_closed" {
			t.Fatalf("%q L3 must fail closed: %+v", role, got)
		}
	}
}
