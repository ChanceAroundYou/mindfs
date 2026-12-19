package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// TaskApprovalRequest asks the approval ledger to open an L3 confirmation card
// on the task activity stream. The concrete store lands in M4; M3 only wires the
// port so the gateway and router can fail closed when it is absent.
type TaskApprovalRequest struct {
	UserID        string         `json:"user_id,omitempty"`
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
	Precondition  map[string]any `json:"precondition,omitempty"`
	DecisionID    string         `json:"decision_id,omitempty"`
}

// ApprovalCreator opens an L3 approval card and returns its id.
type ApprovalCreator interface {
	CreateTaskApproval(ctx context.Context, in TaskApprovalRequest) (approvalID string, err error)
}

// ErrApprovalStoreNotReady is returned until the real approval ledger is wired
// in M4. It is explicit so callers can map it to 501 instead of silently
// dropping the requested L3 action.
var ErrApprovalStoreNotReady = errors.New("approval_store_not_ready")

// validateCreateApprovalAction makes sure a create_approval action describes a
// concrete action and never smuggles a target from another task.
func validateCreateApprovalAction(brief *SituationBrief, action RouterAction) error {
	if strings.TrimSpace(action.ApprovalAction) == "" {
		return errors.New("create_approval requires action_kind")
	}
	if strings.TrimSpace(action.Summary) == "" {
		return errors.New("create_approval requires summary")
	}
	if len(action.Summary) > 500 {
		return errors.New("create_approval summary exceeds 500 bytes")
	}
	if strings.TrimSpace(action.Reason) == "" {
		return errors.New("create_approval requires reason")
	}
	if len(action.Reason) > 1000 {
		return errors.New("create_approval reason exceeds 1000 bytes")
	}
	if other, _ := action.ApprovalTarget["task_id"].(string); strings.TrimSpace(other) != "" {
		if brief == nil || strings.TrimSpace(other) != strings.TrimSpace(brief.Task.ID) {
			return fmt.Errorf("create_approval cannot target another task %q", other)
		}
	}
	return nil
}

// createApprovalTool lets the Router hand an out-of-scope L3 action to a human
// instead of executing it. It only records the action; the apply phase creates
// the approval card through ApprovalCreator.
func (e *routerToolEnv) createApprovalTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_create_approval",
		Object:      RouterToolUser,
		Action:      "create_approval",
		Description: "Request human approval for an L3 action you must not execute yourself. Records the intended action, target and reason; a human approves or rejects it.",
		Class:       RouterToolWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action_kind": map[string]any{
					"type":        "string",
					"description": "The action that will run after approval (e.g. skip_node, task.patch_run_graph, workflow.publish_global).",
				},
				"summary": map[string]any{
					"type":        "string",
					"description": "One-line, user-facing summary for the approval card (max 500 bytes).",
				},
				"target": map[string]any{
					"type":        "object",
					"description": "Target resource identifiers; task_id must be the current task.",
				},
				"payload": map[string]any{
					"type":        "object",
					"description": "Optional structured execution parameters.",
				},
				"precondition": map[string]any{
					"type":        "object",
					"description": "Optional CAS anchors required at execution time (e.g. workflow_id, scope, base_draft_revision).",
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "Why this action needs human approval (max 1000 bytes).",
				},
			},
			"required": []string{"action_kind", "summary", "reason"},
		},
		Handler: func(_ context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				ActionKind   string         `json:"action_kind"`
				Summary      string         `json:"summary"`
				Target       map[string]any `json:"target"`
				Payload      map[string]any `json:"payload"`
				Precondition map[string]any `json:"precondition"`
				Reason       string         `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			action := RouterAction{
				Kind:                 RouterActionCreateApproval,
				ApprovalAction:       strings.TrimSpace(args.ActionKind),
				ApprovalTarget:       args.Target,
				ApprovalPayload:      args.Payload,
				ApprovalPrecondition: args.Precondition,
				Summary:              strings.TrimSpace(args.Summary),
				Reason:               strings.TrimSpace(args.Reason),
			}
			if err := validateCreateApprovalAction(e.brief, action); err != nil {
				return "", err
			}
			return e.record(action)
		},
	}
}
