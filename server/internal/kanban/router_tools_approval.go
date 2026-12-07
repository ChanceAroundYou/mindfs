package kanban

import "context"

// TaskApprovalRequest asks the approval ledger to open an L3 confirmation card
// on the task activity stream. The concrete store lands in M4; M3 only wires the
// port so the gateway and router can fail closed when it is absent.
type TaskApprovalRequest struct {
	RootID        string         `json:"root_id"`
	TaskID        string         `json:"task_id"`
	SessionKey    string         `json:"session_key,omitempty"`
	OriginNode    string         `json:"origin_node,omitempty"`
	OriginRootID  string         `json:"origin_root_id"`
	OriginTaskID  string         `json:"origin_task_id,omitempty"`
	OriginSession string         `json:"origin_session_key,omitempty"`
	CallerRole    string         `json:"caller_role,omitempty"`
	CallerAgent   string         `json:"caller_agent,omitempty"`
	TargetNode    string         `json:"target_node,omitempty"`
	TargetRootID  string         `json:"target_root_id,omitempty"`
	ActionKind    string         `json:"action_kind"`
	Summary       string         `json:"summary"`
	Reason        string         `json:"reason"`
	Payload       map[string]any `json:"payload,omitempty"`
	DecisionID    string         `json:"decision_id,omitempty"`
}

// ApprovalCreator opens an L3 approval card and returns its id.
type ApprovalCreator interface {
	CreateTaskApproval(ctx context.Context, in TaskApprovalRequest) (approvalID string, err error)
}
