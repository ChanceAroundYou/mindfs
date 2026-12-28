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

// Project Router 1c / R01-R02：worker 不因身份免审。普通 L2/L2-W 仍放行并审计；
// 删除、停止、外部发布等 L3 与 R02 七类边界必须走用户审批。
func TestPolicyWorkerNotExemptFromR02OrL3(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, NodeName: "home", TaskID: "task_1", SessionKey: "sess_1"}

	allowed := []PolicyInput{
		{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskMessage, TargetTaskID: "task_2"},
		{Caller: worker, Action: ActionTaskMutation, TargetTaskID: "task_2"},
		{Caller: worker, Action: ActionTaskMessage, TargetNode: "pc-wsl", TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionSessionCompact, TargetSessionKey: "sess_other"},
		{Caller: worker, Action: ActionSessionFork},
		{Caller: worker, Action: ActionWorkflowCreate},
		{Caller: worker, Action: ActionWorkflowPatchApply},
		{Caller: worker, Action: ActionWorkflowPublish},
		{Caller: worker, Action: ActionTaskRetryNode, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskSkipNode, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskCancelNode, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskPatchRunGraph, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskSpawn, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskCancel, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskReopen, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskCreate, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskArchive, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskComplete, TargetTaskID: "task_1"},
	}
	for _, in := range allowed {
		if got := EvaluatePolicy(in); got.Decision != DecisionAllow || !got.AuditRequired {
			t.Fatalf("worker %s must be allowed and audited: %+v", in.Action, got)
		}
	}

	approval := []PolicyInput{
		{Caller: worker, Action: ActionTaskDelete, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionTaskTerminate, TargetTaskID: "task_1"},
		{Caller: worker, Action: ActionSessionDelete},
		{Caller: worker, Action: ActionWorkflowDelete},
		{Caller: worker, Action: ActionWorkflowPublishGlobal},
		{Caller: worker, Action: ActionWorkflowPublishOverwrite},
		{Caller: worker, Action: ActionScheduleDelete},
		{Caller: worker, Action: ActionServiceStop},
		{Caller: worker, Action: ActionBillingSpend},
		{Caller: worker, Action: ActionExternalPublish},
		{Caller: worker, Action: ActionProjectDirection},
		{Caller: worker, Action: ActionSecretCreate},
		{Caller: worker, Action: ActionSecretRotate},
		{Caller: worker, Action: ActionPermissionModify},
		{Caller: worker, Action: ActionWorktreeTeardown},
		{Caller: worker, Action: ActionTaskCancel, TargetRunning: true},
		{Caller: worker, Action: ActionTaskCancel, TargetNode: "pc-wsl"},
	}
	for _, in := range approval {
		got := EvaluatePolicy(in)
		if got.Decision != DecisionRequireApproval || got.ActionStatus != "pending_approval" || got.ExitCode != 12 || got.AuditRequired {
			t.Fatalf("worker %s must require user approval: %+v", in.Action, got)
		}
	}
}

func TestPolicyUnknownActionFailsClosed(t *testing.T) {
	for _, role := range []CallerRole{RoleChat, RoleWorker, RoleOperator, RoleLocalCLI, RoleSchedule} {
		got := EvaluatePolicy(PolicyInput{Caller: CallerIdentity{Role: role}, Action: ActionKind("bogus.action")})
		if got.Decision != DecisionFailClosed || got.ExitCode != 13 || got.Code != "unknown_action" || got.ActionStatus != "fail_closed" {
			t.Fatalf("role=%s unknown action must fail closed: %+v", role, got)
		}
	}
}

func TestPolicyR02BoundariesSharedForNonOperator(t *testing.T) {
	for _, action := range []ActionKind{
		ActionServiceStop, ActionBillingSpend, ActionExternalPublish, ActionProjectDirection,
		ActionSecretCreate, ActionSecretRotate, ActionPermissionModify,
	} {
		for _, role := range []CallerRole{RoleChat, RoleWorker} {
			got := EvaluatePolicy(PolicyInput{Caller: CallerIdentity{Role: role}, Action: action})
			if got.Decision != DecisionRequireApproval || got.ExitCode != 12 {
				t.Fatalf("%s %s must require approval: %+v", role, action, got)
			}
		}
		if got := EvaluatePolicy(PolicyInput{Caller: CallerIdentity{Role: RoleOperator}, Action: action}); got.Decision != DecisionAllow {
			t.Fatalf("operator %s must be allowed: %+v", action, got)
		}
		if got := EvaluatePolicy(PolicyInput{Caller: CallerIdentity{Role: RoleLocalCLI}, Action: action}); got.Decision != DecisionFailClosed || got.Code != "operator_identity_required" {
			t.Fatalf("headless %s must fail closed: %+v", action, got)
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

func TestProjectRenewalAndTakeoverActionsAreClassified(t *testing.T) {
	for _, action := range []ActionKind{ActionProjectRouterRenewRead, ActionProjectRouterRenewTask, ActionProjectRouterTakeover} {
		decision := EvaluatePolicy(PolicyInput{Caller: CallerIdentity{Role: RoleOperator}, Action: action})
		if decision.Decision != DecisionAllow {
			t.Fatalf("%s: %+v", action, decision)
		}
		class, ok := actionClassFor(PolicyInput{Action: action})
		if !ok || class.ReadOnly {
			t.Fatalf("%s has no write classification: %+v", action, class)
		}
	}
}

func TestWorkflowWorkerCannotCompleteTask(t *testing.T) {
	worker := CallerIdentity{Role: RoleWorker, TaskID: "task_1", RunflowID: "run_1", RunflowNodeID: "node_1"}
	got := EvaluatePolicy(PolicyInput{Caller: worker, Action: ActionTaskComplete, TargetTaskID: "task_1"})
	if got.Decision == DecisionAllow {
		t.Fatalf("workflow worker completed task: %+v", got)
	}
}
