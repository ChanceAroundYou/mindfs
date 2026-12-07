package agentgw

import "strings"

// DecisionKind classifies the governance verdict for a mutating gateway call.
type DecisionKind string

const (
	DecisionAllow           DecisionKind = "allow"
	DecisionWarnConfirm     DecisionKind = "warn_confirm"     // CLI exit 10
	DecisionEscalateRouter  DecisionKind = "escalate_router"  // CLI exit 11
	DecisionRequireApproval DecisionKind = "require_approval" // CLI exit 12
	DecisionFailClosed      DecisionKind = "fail_closed"      // CLI exit 13
)

// ActionKind names a gateway operation. The layer (L0–L3) is derived from it.
type ActionKind string

const (
	// L0 read-only / validation / dry-run.
	ActionRead ActionKind = "read"

	// L1 collaboration.
	ActionSessionCreate ActionKind = "session.create"
	ActionSessionSend   ActionKind = "session.send"

	// L2 regular writes.
	ActionSessionFork        ActionKind = "session.fork"
	ActionSessionCompact     ActionKind = "session.compact"
	ActionSessionArchive     ActionKind = "session.archive"
	ActionSessionRepoint     ActionKind = "session.repoint"
	ActionTaskCreate         ActionKind = "task.create"
	ActionTaskMessage        ActionKind = "task.message"
	ActionTaskStart          ActionKind = "task.start"
	ActionTaskPause          ActionKind = "task.pause"
	ActionTaskResume         ActionKind = "task.resume"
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
}

// PolicyDecision is the verdict and the structured CLI contract that follows it.
type PolicyDecision struct {
	Decision      DecisionKind `json:"decision"`
	ActionStatus  string       `json:"action_status,omitempty"`
	ExitCode      int          `json:"exit_code"`
	AuditRequired bool         `json:"audit_required,omitempty"`
	Code          string       `json:"code,omitempty"`
	Message       string       `json:"message,omitempty"`
}

type policyLayer int

const (
	layerL0 policyLayer = iota
	layerL1
	layerL2
	layerL2W
	layerL3
)

// workerLowRiskL2 is the only L2 surface a worker may perform itself (with
// --confirm --reason). Everything else L2 needs a human or the task router.
func workerLowRiskL2(action ActionKind) bool {
	switch action {
	case ActionTaskMessage, ActionWorkflowCreate, ActionWorkflowPatchApply, ActionSessionCompact:
		return true
	default:
		return false
	}
}

// workerSchedulingL2W lists regular L2 task mutations that must escalate to the
// task router when issued by a worker on its own task (Spec §5.6).
func workerSchedulingL2W(action ActionKind) bool {
	switch action {
	case ActionTaskPause, ActionTaskCancel, ActionTaskReopen, ActionTaskCreate:
		return true
	default:
		return false
	}
}

func isCrossNode(in PolicyInput) bool {
	target := strings.TrimSpace(in.TargetNode)
	caller := strings.TrimSpace(in.Caller.NodeName)
	return target != "" && caller != "" && target != caller
}

func isCrossTask(in PolicyInput) bool {
	target := strings.TrimSpace(in.TargetTaskID)
	caller := strings.TrimSpace(in.Caller.TaskID)
	return target != "" && caller != "" && target != caller
}

func isCrossSession(in PolicyInput) bool {
	target := strings.TrimSpace(in.TargetSessionKey)
	caller := strings.TrimSpace(in.Caller.SessionKey)
	return target != "" && caller != "" && target != caller
}

func policyLayerFor(in PolicyInput) policyLayer {
	switch in.Action {
	case ActionRead:
		return layerL0
	case ActionSessionCreate, ActionSessionSend:
		return layerL1
	case ActionSessionDelete, ActionTaskDelete, ActionTaskTerminate,
		ActionWorkflowPublishGlobal, ActionWorkflowPublishOverwrite,
		ActionWorkflowDelete, ActionScheduleDelete:
		return layerL3
	case ActionTaskCancel:
		if in.TargetRunning || isCrossNode(in) {
			return layerL3
		}
		return layerL2
	case ActionTaskRetryNode, ActionTaskSkipNode, ActionTaskCancelNode,
		ActionTaskPatchRunGraph, ActionTaskSpawn:
		return layerL2W
	default:
		return layerL2
	}
}

// EvaluatePolicy is the single two-tier / three-tier governance decision point.
// The gateway enforces it before forwarding any mutating call.
func EvaluatePolicy(in PolicyInput) PolicyDecision {
	layer := policyLayerFor(in)
	role := in.Caller.Role

	if layer == layerL0 || layer == layerL1 {
		return PolicyDecision{Decision: DecisionAllow}
	}

	switch role {
	case RoleOperatorTTY:
		return PolicyDecision{Decision: DecisionAllow}
	case RoleChat:
		if layer == layerL3 {
			return PolicyDecision{Decision: DecisionRequireApproval, ActionStatus: "pending_approval", ExitCode: 12,
				Message: "high-risk action requires user approval"}
		}
		return PolicyDecision{Decision: DecisionAllow}
	case RoleWorker:
		if layer == layerL3 || isCrossNode(in) || isCrossTask(in) {
			return PolicyDecision{Decision: DecisionRequireApproval, ActionStatus: "pending_approval", ExitCode: 12,
				Message: "worker action requires user approval"}
		}
		if layer == layerL2W || workerSchedulingL2W(in.Action) {
			return PolicyDecision{Decision: DecisionEscalateRouter, ActionStatus: "escalated", ExitCode: 11,
				Code: "escalate_to_router_required", Message: "task scheduling changes must be resolved by the task router"}
		}
		if !workerLowRiskL2(in.Action) || (in.Action == ActionSessionCompact && isCrossSession(in)) {
			return PolicyDecision{Decision: DecisionRequireApproval, ActionStatus: "pending_approval", ExitCode: 12,
				Message: "worker action requires user approval"}
		}
		if !in.Confirm || strings.TrimSpace(in.Reason) == "" {
			return PolicyDecision{Decision: DecisionWarnConfirm, ActionStatus: "warn_confirm", ExitCode: 10,
				Code: "worker_confirm_required", Message: "retry with --confirm --reason <why> to perform this write on your own"}
		}
		return PolicyDecision{Decision: DecisionAllow, AuditRequired: true}
	default: // RoleHeadless, RoleSchedule, or unknown role: fail closed on L2-W and L3.
		if layer == layerL3 {
			return PolicyDecision{
				Decision: DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
				Code: "headless_l3_denied", Message: "headless callers may not perform L3 actions",
			}
		}
		if layer == layerL2W {
			return PolicyDecision{
				Decision: DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
				Code: "headless_l2w_denied", Message: "headless callers may not request task scheduling changes",
			}
		}
		return PolicyDecision{Decision: DecisionAllow}
	}
}
