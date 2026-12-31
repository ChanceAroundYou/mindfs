package agentgw

import (
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/controlsync"
)

// DecisionKind classifies the governance verdict for a mutating gateway call.
type DecisionKind string

const (
	DecisionAllow           DecisionKind = "allow"
	DecisionWarnConfirm     DecisionKind = "warn_confirm"     // CLI exit 10
	DecisionEscalateRouter  DecisionKind = "escalate_router"  // CLI exit 11
	DecisionRequireApproval DecisionKind = "require_approval" // CLI exit 12
	DecisionFailClosed      DecisionKind = "fail_closed"      // CLI exit 13
)

// ActionKind names a gateway operation. The layer (L0–L3) and R02 consequences
// are derived from the shared actionclass table, never from a local copy.
type ActionKind string

const (
	// L0 read-only / validation / dry-run.
	ActionRead ActionKind = "read"

	// L1 collaboration.
	ActionSessionCreate ActionKind = "session.create"
	ActionSessionSend   ActionKind = "session.send"

	// L2 regular writes.
	ActionSessionFork    ActionKind = "session.fork"
	ActionSessionCompact ActionKind = "session.compact"
	ActionSessionArchive ActionKind = "session.archive"
	ActionSessionRepoint ActionKind = "session.repoint"

	ActionProjectRouterStatus       ActionKind = "project.router.status"
	ActionProjectRouterSelect       ActionKind = "project.router.select"
	ActionProjectRouterCreate       ActionKind = "project.router.create_task"
	ActionProjectRouterEditDocument ActionKind = "project.router.edit_document"
	ActionProjectRouterRenewRead    ActionKind = "project.router.renew_read"
	ActionProjectRouterRenewTask    ActionKind = "project.router.renew_task"
	ActionProjectRouterTakeover     ActionKind = "project.router.takeover_task"

	ActionTaskCreate         ActionKind = "task.create"
	ActionTaskMessage        ActionKind = "task.message"
	ActionTaskStart          ActionKind = "task.start"
	ActionTaskMutation       ActionKind = "task.mutation"
	ActionTaskArchive        ActionKind = "task.archive"
	ActionTaskComplete       ActionKind = "task.complete"
	ActionTaskCancel         ActionKind = "task.cancel"
	ActionTaskReopen         ActionKind = "task.reopen"
	ActionWorkflowCreate     ActionKind = "workflow.create"
	ActionWorkflowPatchApply ActionKind = "workflow.patch_apply"
	ActionWorkflowPublish    ActionKind = "workflow.publish"
	ActionScheduleCreate     ActionKind = "schedule.create"
	ActionScheduleUpdate     ActionKind = "schedule.update"
	ActionScheduleRun        ActionKind = "schedule.run"

	// L2-W task scheduling changes: a worker must escalate to its router.
	ActionTaskRetryNode     ActionKind = "task.retry_node"
	ActionTaskSkipNode      ActionKind = "task.skip_node"
	ActionTaskCancelNode    ActionKind = "task.cancel_node"
	ActionTaskPatchRunGraph ActionKind = "task.patch_run_graph"
	ActionTaskSpawn         ActionKind = "task.spawn"

	// L3 high-risk / shared / destructive writes.
	ActionSessionDelete            ActionKind = "session.delete"
	ActionTaskDelete               ActionKind = "task.delete"
	ActionTaskTerminate            ActionKind = "task.terminate"
	ActionWorkflowPublishGlobal    ActionKind = "workflow.publish_global"
	ActionWorkflowPublishOverwrite ActionKind = "workflow.publish_overwrite"
	ActionWorkflowDelete           ActionKind = "workflow.delete"
	ActionScheduleDelete           ActionKind = "schedule.delete"

	// 1c shared actions: takeover / terminal management and R02 boundaries.
	ActionTaskTakeover              ActionKind = "task.takeover"
	ActionTaskRename                ActionKind = "task.rename"
	ActionTaskUnarchive             ActionKind = "task.unarchive"
	ActionTaskSummarize             ActionKind = "task.summarize"
	ActionServiceStop               ActionKind = "service.stop"
	ActionBillingSpend              ActionKind = "billing.spend"
	ActionExternalPublish           ActionKind = "external.publish"
	ActionProjectDirection          ActionKind = "project.direction.change"
	ActionSecretCreate              ActionKind = "secret.create"
	ActionSecretRotate              ActionKind = "secret.rotate"
	ActionPermissionModify          ActionKind = "permission.modify"
	ActionSessionMaintenanceRescue  ActionKind = "session.maintenance.rescue"
	ActionSessionMaintenanceRestore ActionKind = "session.maintenance.restore"
	ActionWorktreeTeardown          ActionKind = "task.worktree.teardown"
	ActionCreateApproval            ActionKind = "approval.create"
	ActionWorkflowSave              ActionKind = "workflow.save"
)

// PolicyInput is the governance context of one gateway call.
type PolicyInput struct {
	Caller           CallerIdentity
	Action           ActionKind
	TargetNode       string // empty means local (Caller.NodeName)
	TargetRootID     string
	TargetTaskID     string
	TargetSessionKey string
	TargetRunning    bool // chat cancelling a running task escalates to L3
	Confirm          bool // client passed --confirm
	Reason           string
	// ProjectRef 来自 1a 项目映射；1b/1c 接入后由服务端从项目存储解析，
	// 客户端不能自行提供可信项目归属。
	ProjectRef controlsync.ProjectRef
}

// PolicyDecision is the verdict and the structured CLI contract that follows it.
type PolicyDecision struct {
	Decision      DecisionKind `json:"decision"`
	ActionStatus  string       `json:"action_status,omitempty"`
	ExitCode      int          `json:"exit_code"`
	AuditRequired bool         `json:"audit_required,omitempty"`
	Code          string       `json:"code,omitempty"`
	Message       string       `json:"message,omitempty"`
	// 1c 委托绑定：放行时携带服务端授权决定的代次、版本与作用域，
	// 供跨节点许可签发绑定；客户端输入不参与填充。
	MandateGeneration int64    `json:"mandate_generation,omitempty"`
	DecisionVersion   int64    `json:"decision_version,omitempty"`
	Scopes            []string `json:"scopes,omitempty"`
}

type policyLayer int

const (
	layerL0 policyLayer = iota
	layerL1
	layerL2
	layerL2W
	layerL3
)

func isCrossNode(in PolicyInput) bool {
	target := strings.TrimSpace(in.TargetNode)
	caller := strings.TrimSpace(in.Caller.NodeName)
	return target != "" && caller != "" && target != caller
}

func actionClassFor(in PolicyInput) (actionclass.ActionClass, bool) {
	return actionclass.Classify(actionclass.Action(in.Action), actionclass.ClassifyFlags{
		TargetRunning: in.TargetRunning,
		CrossNode:     isCrossNode(in),
	})
}

func policyLayerFor(in PolicyInput) policyLayer {
	class, ok := actionClassFor(in)
	if !ok {
		return layerL2
	}
	switch class.Layer {
	case actionclass.LayerRead:
		return layerL0
	case actionclass.LayerCollab:
		return layerL1
	case actionclass.LayerWorkerSchedule:
		return layerL2W
	case actionclass.LayerHighRisk:
		return layerL3
	default:
		return layerL2
	}
}

func actionClassRole(role CallerRole) actionclass.ActorRole {
	switch role {
	case RoleOperator:
		return actionclass.RoleOperator
	case RoleChat:
		return actionclass.RoleChat
	case RoleWorker:
		return actionclass.RoleWorker
	case RoleSchedule:
		return actionclass.RoleSchedule
	case RoleLocalCLI:
		return actionclass.RoleLocalCLI
	default:
		return actionclass.ActorRole(role)
	}
}

// EvaluatePolicy is the single two-tier / three-tier governance decision point.
// The gateway enforces it before forwarding any mutating call. Classification
// and R02 consequences come from the shared actionclass table used by API and
// Router, so entry points cannot drift from each other.
func EvaluatePolicy(in PolicyInput) PolicyDecision {
	if in.Caller.Role == RoleWorker && strings.TrimSpace(in.Caller.RunflowNodeID) != "" && in.Action == ActionTaskComplete {
		return PolicyDecision{Decision: DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
			Code: "workflow_worker_cannot_complete_task", Message: "workflow workers deliver node results; task completion requires the project owner or operator"}
	}
	class, ok := actionClassFor(in)
	if !ok {
		return PolicyDecision{
			Decision: DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
			Code: string(actionclass.CodeUnknownAction), Message: "unknown action fails closed",
		}
	}
	if class.Layer == actionclass.LayerRead || class.Layer == actionclass.LayerCollab {
		return PolicyDecision{Decision: DecisionAllow}
	}
	role := actionClassRole(in.Caller.Role)
	if role == actionclass.RoleOperator {
		return PolicyDecision{Decision: DecisionAllow}
	}
	if class.NeedsUserApproval(role) {
		switch role {
		case actionclass.RoleChat, actionclass.RoleRouter, actionclass.RoleWorker:
			// R01/R02：Worker 不因身份免审；R02 七类边界与 L3 都需要用户审批，
			// 内部授权消息不能代替用户决定。
			return PolicyDecision{
				Decision: DecisionRequireApproval, ActionStatus: "pending_approval", ExitCode: 12,
				Message: "R02 or high-risk action requires user approval",
			}
		default:
			return PolicyDecision{
				Decision: DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
				Code: "operator_identity_required", Message: "L3/R02 actions require an authenticated operator or an authorized agent",
			}
		}
	}
	if in.Caller.Role == RoleWorker {
		// Worker 的普通 L2/L2-W 变更仍放行但保留审计标记；R02/L3 已在上方要求审批。
		return PolicyDecision{Decision: DecisionAllow, AuditRequired: true}
	}
	return PolicyDecision{Decision: DecisionAllow}
}
