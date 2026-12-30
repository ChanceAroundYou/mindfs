package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
)

const (
	projectActionToolName           = "router_start_runflow"
	projectActionDecisionKind       = "project_action_start_workflow"
	projectActionScopeStartWorkflow = "start_workflow"
	projectActionPayloadVersion     = 1
)

// ProjectActionTurnOptions 显式启用项目回合的单动作启动工具。Executor 为空时使用
// 生产 Runflow 启动适配器；测试注入假执行器，但授权/依赖/撤销 gate 始终由服务端
// 项目绑定与持久决定构造。Pilot 非空时表示服务端显式登记的单任务试点回合：
// 目标须经 ProjectCutover.ResolveTask/ResolveMain 核验，且不会预造 action_id 授权。
type ProjectActionTurnOptions struct {
	Executor ProjectActionExecutor
	Pilot    *ProjectDialogActionPilot
	pilots   map[string]*ProjectDialogActionPilot
}

type projectActionDecisionPayload struct {
	Version           int                   `json:"version"`
	Ref               projectref.ProjectRef `json:"ref"`
	RootID            string                `json:"root_id"`
	ProjectID         string                `json:"project_id"`
	ContextKey        string                `json:"context_key"`
	OwnerID           string                `json:"owner_id"`
	BindingGeneration int64                 `json:"binding_generation"`
	ActionSeq         int                   `json:"action_seq"`
	TaskID            string                `json:"task_id"`
	GraphDigest       string                `json:"graph_digest"`
	SessionMode       string                `json:"session_mode"`
	DependsOn         []string              `json:"depends_on,omitempty"`
	EditRevision      int64                 `json:"edit_revision,omitempty"`
	Goal              string                `json:"goal,omitempty"`
	Acceptance        []string              `json:"acceptance,omitempty"`
	SourceWorkflow    *WorkflowVersion      `json:"source_workflow,omitempty"`
	WorkflowVersion   WorkflowVersion       `json:"workflow_version"`
}

func loadProjectDecisionByID(ctx context.Context, store *TaskStore, projectID, decisionID string) (ProjectDecision, bool, error) {
	if store == nil || store.db == nil {
		return ProjectDecision{}, false, errors.New("project action: task store unavailable")
	}
	var dec ProjectDecision
	var created string
	err := store.db.QueryRowContext(ctx, `
SELECT project_id, decision_id, version, request_id, kind, payload_json, created_at
FROM project_decisions WHERE project_id = ? AND decision_id = ?`,
		strings.TrimSpace(projectID), strings.TrimSpace(decisionID)).
		Scan(&dec.ProjectID, &dec.DecisionID, &dec.Version, &dec.RequestID, &dec.Kind, &dec.PayloadJSON, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDecision{}, false, nil
	}
	if err != nil {
		return ProjectDecision{}, false, fmt.Errorf("project action: load decision: %w", err)
	}
	dec.CreatedAt = parseProjectTime(created)
	return dec, true, nil
}

func decodeProjectActionPayload(raw string) (projectActionDecisionPayload, error) {
	var payload projectActionDecisionPayload
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &payload); err != nil {
		return projectActionDecisionPayload{}, fmt.Errorf("project action: decode decision payload: %w", err)
	}
	if payload.Version != projectActionPayloadVersion {
		return projectActionDecisionPayload{}, fmt.Errorf("project action: unsupported payload version %d", payload.Version)
	}
	return payload, nil
}

func validateProjectActionPayload(payload projectActionDecisionPayload, action ProjectAction) error {
	if strings.TrimSpace(payload.GraphDigest) == "" || payload.GraphDigest != action.GraphDigest {
		return fmt.Errorf("project action: graph digest mismatch")
	}
	if payload.Ref.ProjectID != action.ProjectID || payload.Ref.RootID != action.RootID ||
		payload.Ref.Revision != action.BindingGeneration {
		return fmt.Errorf("project action: binding ref mismatch")
	}
	if payload.RootID != action.RootID || payload.ProjectID != action.ProjectID ||
		payload.ContextKey != action.ContextKey || payload.ActionSeq != action.ActionSeq ||
		payload.TaskID != action.TaskID || payload.BindingGeneration != action.BindingGeneration {
		return fmt.Errorf("project action: decision payload does not match action identity")
	}
	if len(payload.WorkflowVersion.Graph.Nodes) == 0 {
		return fmt.Errorf("project action: frozen workflow graph is empty")
	}
	if digest := WorkflowGraphHash(payload.WorkflowVersion.Graph); digest == "" || digest != action.GraphDigest {
		return fmt.Errorf("project action: frozen workflow graph hash mismatch")
	}
	if payload.EditRevision < 0 {
		return errors.New("project action: invalid edit revision")
	}
	return nil
}

func loadProjectActionDecision(ctx context.Context, store *TaskStore, action ProjectAction) (ProjectDecision, projectActionDecisionPayload, error) {
	dec, found, err := loadProjectDecisionByID(ctx, store, action.ProjectID, action.DecisionID)
	if err != nil {
		return ProjectDecision{}, projectActionDecisionPayload{}, err
	}
	if !found {
		return ProjectDecision{}, projectActionDecisionPayload{}, errors.New("project action: authoritative decision not found")
	}
	if dec.Kind != projectActionDecisionKind {
		return ProjectDecision{}, projectActionDecisionPayload{}, fmt.Errorf("project action: unexpected decision kind %q", dec.Kind)
	}
	if dec.Version != action.ExpectedVersion {
		return ProjectDecision{}, projectActionDecisionPayload{}, fmt.Errorf(
			"project action: decision version %d does not match expected %d", dec.Version, action.ExpectedVersion)
	}
	payload, err := decodeProjectActionPayload(dec.PayloadJSON)
	if err != nil {
		return ProjectDecision{}, projectActionDecisionPayload{}, err
	}
	if err := validateProjectActionPayload(payload, action); err != nil {
		return ProjectDecision{}, projectActionDecisionPayload{}, err
	}
	if err := checkProjectTaskEditRevision(ctx, store, action.TaskID, payload.EditRevision); err != nil {
		return ProjectDecision{}, projectActionDecisionPayload{}, err
	}
	return dec, payload, nil
}

func projectActionSourceWorkflow(payload projectActionDecisionPayload) WorkflowVersion {
	if payload.SourceWorkflow != nil {
		return *payload.SourceWorkflow
	}
	return payload.WorkflowVersion
}

func verifyProjectTurnBinding(ctx context.Context, store *TaskStore, turn *ProjectContextTurn) error {
	return verifyProjectTurnBindingForReplay(ctx, store, turn, turn.liveProjectTargets && turn.LiveProjectOwner(ctx))
}

func verifyProjectTurnBindingForReplay(ctx context.Context, store *TaskStore, turn *ProjectContextTurn, allowStaleVersion bool) error {
	if store == nil || store.db == nil || turn == nil {
		return errors.New("project action: turn binding unavailable")
	}
	var ownerID, nodeID, rootID, rootInstance, taskID string
	var revision int64
	err := store.db.QueryRowContext(ctx, `
SELECT owner_id, node_id, root_id, root_instance, revision, task_id
FROM project_contexts WHERE project_id = ? AND context_key = ?`,
		turn.ProjectID, turn.ContextKey).Scan(&ownerID, &nodeID, &rootID, &rootInstance, &revision, &taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("project action: project context binding missing")
	}
	if err != nil {
		return fmt.Errorf("project action: load context binding: %w", err)
	}
	if ownerID != turn.OwnerID || nodeID != turn.Ref.NodeID || rootID != turn.RootID ||
		rootInstance != turn.Ref.RootInstance || revision != turn.Ref.Revision || taskID != turn.TaskID {
		return fmt.Errorf("project action: project context binding is stale")
	}
	owner, found, err := NewProjectOwnership(store, turn.Ref.NodeID, nil).ProjectOwner(ctx, turn.ProjectID)
	if err != nil {
		return fmt.Errorf("project action: load project owner: %w", err)
	}
	if !found || owner.OwnerID != turn.OwnerID || owner.NodeID != turn.Ref.NodeID ||
		owner.RootID != turn.RootID || owner.RootInstance != turn.Ref.RootInstance ||
		owner.Revision != turn.Ref.Revision || (!allowStaleVersion && owner.DecisionVersion != turn.AuthorizationVersion()) {
		return fmt.Errorf("project action: project owner binding or decision version is stale")
	}
	return nil
}

func verifyStoredProjectBinding(ctx context.Context, store *TaskStore, ref projectref.ProjectRef, ownerID, taskID string) error {
	if store == nil || store.db == nil {
		return errors.New("project action: task store unavailable")
	}
	if err := validateProjectRef(ref); err != nil {
		return err
	}
	ownerID, taskID = strings.TrimSpace(ownerID), strings.TrimSpace(taskID)
	if ownerID == "" || taskID == "" {
		return errors.New("project action: owner and task binding required")
	}
	owner, found, err := NewProjectOwnership(store, ref.NodeID, nil).ProjectOwner(ctx, ref.ProjectID)
	if err != nil {
		return fmt.Errorf("project action: load project owner: %w", err)
	}
	if !found || owner.OwnerID != ownerID || owner.NodeID != ref.NodeID ||
		owner.RootID != ref.RootID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
		return fmt.Errorf("project action: project owner binding is stale")
	}
	rows, err := store.db.QueryContext(ctx, `
SELECT owner_id, node_id, root_id, root_instance, revision
FROM project_contexts WHERE project_id = ? AND root_id = ? AND task_id = ?`,
		ref.ProjectID, ref.RootID, taskID)
	if err != nil {
		return fmt.Errorf("project action: load task binding: %w", err)
	}
	defer rows.Close()
	matched := false
	for rows.Next() {
		var gotOwner, gotNode, gotRoot, gotInstance string
		var gotRevision int64
		if err := rows.Scan(&gotOwner, &gotNode, &gotRoot, &gotInstance, &gotRevision); err != nil {
			return fmt.Errorf("project action: scan task binding: %w", err)
		}
		if gotOwner != ownerID || gotNode != ref.NodeID || gotRoot != ref.RootID ||
			gotInstance != ref.RootInstance || gotRevision != ref.Revision {
			return fmt.Errorf("project action: task binding is stale")
		}
		matched = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("project action: read task binding: %w", err)
	}
	if !matched {
		return fmt.Errorf("project action: task %s is not bound to this project root", taskID)
	}
	return nil
}

func projectActionAuthorized(ctx context.Context, store *TaskStore, ref projectref.ProjectRef, actionID, scope string) (bool, error) {
	if store == nil || store.db == nil {
		return false, errors.New("project action: task store unavailable")
	}
	var got string
	err := store.db.QueryRowContext(ctx, `
SELECT scope FROM project_authorized_actions
WHERE project_id = ? AND node_id = ? AND root_id = ? AND root_instance = ? AND revision = ? AND action_id = ?`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, strings.TrimSpace(actionID)).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("project action: load authorization: %w", err)
	}
	return strings.TrimSpace(got) == scope, nil
}

func projectActionRevoked(ctx context.Context, store *TaskStore, ref projectref.ProjectRef, actionID string) (bool, error) {
	if store == nil || store.db == nil {
		return false, errors.New("project action: task store unavailable")
	}
	var one int
	err := store.db.QueryRowContext(ctx, `
SELECT 1 FROM project_stops
WHERE project_id = ? AND node_id = ? AND root_id = ? AND action_id = ? AND state = 'confirmed' LIMIT 1`,
		ref.ProjectID, ref.NodeID, ref.RootID, strings.TrimSpace(actionID)).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("project action: load confirmed stop: %w", err)
	}
	return true, nil
}
