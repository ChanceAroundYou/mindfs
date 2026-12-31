package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// checkProjectActionSelection enforces the oldest queued user instruction, not
// a workflow choice inferred from a model's text. The queue remains durable
// until the project turn is processed.
func checkProjectActionSelection(ctx context.Context, store *TaskStore, activity *ActivityService, task Task, chosen WorkflowVersion) error {
	messages, err := store.MessageQueue().ListPendingForTarget(ctx, MessageTarget{TaskID: task.ID, Kind: MessageTargetRouter})
	if err != nil {
		return err
	}
	for _, msg := range messages {
		if !isTaskMessageKey(msg.IdempotencyKey) {
			continue
		}
		p, err := decodeTaskMessagePayload(msg.PayloadJSON)
		if err != nil {
			return err
		}
		if p.Origin != "" && p.Origin != ProjectDialogOriginUser {
			continue
		}
		if p.Deferred {
			return fmt.Errorf("%w: task instruction has not been started", ErrProjectActionSubmitInvalid)
		}
		if err := checkSelectedProfile(p.selection(), chosen.Graph); err != nil {
			return err
		}
		switch p.WorkflowChoice {
		case CommentWorkflowChoiceDisabled:
			if !sameProjectDirect(p.selection(), msg.Body, chosen) {
				return fmt.Errorf("%w: only the requested direct turn is allowed", ErrProjectActionSubmitInvalid)
			}
		case CommentWorkflowChoiceSpecified:
			ref := strings.TrimSpace(p.WorkflowVersionID)
			if ref == "" {
				return fmt.Errorf("%w: selected workflow version is missing", ErrProjectActionSubmitInvalid)
			}
			var expected WorkflowVersion
			if p.ProjectWorkflowSnapshot != nil {
				expected = *p.ProjectWorkflowSnapshot
				if expected.Version != ref {
					return fmt.Errorf("%w: selected workflow snapshot mismatch", ErrProjectActionSubmitInvalid)
				}
			} else {
				expected, err = activity.resolveWorkflowVersion(ctx, msg.Body, CommentWorkflowChoiceSpecified, &ref)
				if err != nil {
					return fmt.Errorf("%w: resolve selected workflow: %v", ErrProjectActionSubmitInvalid, err)
				}
			}
			if expected.WorkflowID != chosen.WorkflowID || expected.Version != chosen.Version || WorkflowGraphHash(expected.Graph) != WorkflowGraphHash(chosen.Graph) {
				return fmt.Errorf("%w: workflow does not match the selected version", ErrProjectActionSubmitInvalid)
			}
		}
		// Only the first user instruction is eligible to start this turn.
		return checkUnqueuedProjectInitialInstruction(ctx, store, task, activity, chosen, msg.ID)
	}
	return checkUnqueuedProjectInitialInstruction(ctx, store, task, activity, chosen, "")
}

// A crash between task insertion and message insertion must not permit an
// unrelated start or silently discard the selected first instruction.
func checkUnqueuedProjectInitialInstruction(ctx context.Context, store *TaskStore, task Task, activity *ActivityService, chosen WorkflowVersion, activeMessageID string) error {
	event, err := loadProjectInitialSelection(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !event.Project || !(event.Intent.Start != nil && !*event.Intent.Start || event.Intent.Choice == CommentWorkflowChoiceSpecified || event.Intent.Choice == CommentWorkflowChoiceDisabled || !event.Intent.turnSelection().empty()) {
		return nil
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		return err
	}
	var delivered int
	if event.Intent.InitialMessageID != "" {
		err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND effect_id=? AND state='resolved'`, task.RootID, task.ID, "task-instruction:"+event.Intent.InitialMessageID).Scan(&delivered)
	} else {
		err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND effect_id LIKE 'task-instruction:%' AND state='resolved'`, task.RootID, task.ID).Scan(&delivered)
	}
	if err != nil {
		return err
	}
	if delivered == 0 && (activeMessageID == "" || event.Intent.InitialMessageID != "" && event.Intent.InitialMessageID != activeMessageID) {
		return fmt.Errorf("%w: initial task instruction is unavailable", ErrProjectActionSubmitInvalid)
	}
	if err := checkSelectedProfile(event.Intent.turnSelection(), chosen.Graph); err != nil {
		return err
	}
	if event.Intent.Choice == CommentWorkflowChoiceDisabled && !sameProjectDirect(event.Intent.turnSelection(), event.Input, chosen) {
		return fmt.Errorf("%w: only the selected direct turn is allowed", ErrProjectActionSubmitInvalid)
	}
	if event.Intent.Choice == CommentWorkflowChoiceSpecified {
		ref := strings.TrimSpace(event.Intent.VersionID)
		if ref == "" {
			return fmt.Errorf("%w: selected workflow version is missing", ErrProjectActionSubmitInvalid)
		}
		var expected WorkflowVersion
		if event.Intent.Snapshot != nil {
			expected = *event.Intent.Snapshot
		} else {
			expected, err = activity.resolveWorkflowVersion(ctx, "", CommentWorkflowChoiceSpecified, &ref)
			if err != nil {
				return fmt.Errorf("%w: resolve selected workflow: %v", ErrProjectActionSubmitInvalid, err)
			}
		}
		if expected.Version != ref || expected.WorkflowID != chosen.WorkflowID || expected.Version != chosen.Version || WorkflowGraphHash(expected.Graph) != WorkflowGraphHash(chosen.Graph) {
			return fmt.Errorf("%w: workflow does not match the selected version", ErrProjectActionSubmitInvalid)
		}
	}
	return nil
}

func projectQueuedWorkflowSnapshot(ctx context.Context, store *TaskStore, taskID, versionID, workflowID string) (*WorkflowVersion, error) {
	if versionID == "" {
		return nil, nil
	}
	messages, err := store.MessageQueue().ListPendingForTarget(ctx, MessageTarget{TaskID: taskID, Kind: MessageTargetRouter})
	if err != nil {
		return nil, err
	}
	for _, msg := range messages {
		if !isTaskMessageKey(msg.IdempotencyKey) {
			continue
		}
		p, err := decodeTaskMessagePayload(msg.PayloadJSON)
		if err != nil {
			return nil, err
		}
		if p.Origin != "" && p.Origin != ProjectDialogOriginUser {
			continue
		}
		if p.WorkflowChoice == CommentWorkflowChoiceDisabled && versionID == WorkflowBuiltInID && (workflowID == "" || workflowID == WorkflowBuiltInID) {
			return projectDirectVersion(p.selection(), msg.Body), nil
		}
		v := p.ProjectWorkflowSnapshot
		if p.WorkflowChoice == CommentWorkflowChoiceSpecified && v != nil && v.Version == versionID && (workflowID == "" || workflowID == v.WorkflowID) {
			return v, nil
		}
		break
	}
	// After the first instruction is processed its queue row is consumed. The
	// creation event retains the pinned snapshot until its first run starts.
	event, err := loadProjectInitialSelection(ctx, store, taskID)
	if err != nil {
		return nil, err
	}
	v := event.Intent.Snapshot
	if event.Intent.Choice == CommentWorkflowChoiceDisabled {
		v = projectDirectVersion(event.Intent.turnSelection(), event.Input)
	}
	if event.Project && (event.Intent.Choice == CommentWorkflowChoiceSpecified || event.Intent.Choice == CommentWorkflowChoiceDisabled) && v != nil && v.Version == versionID && (workflowID == "" || workflowID == v.WorkflowID) {
		return v, nil
	}
	return nil, nil
}

type projectSelection struct {
	Agent       string `json:"agent"`
	Model       string `json:"model"`
	Effort      string `json:"effort"`
	FastService string `json:"fast_service"`
	Mode        string `json:"mode"`
}

func (p projectSelection) turnSelection() TurnSelection { return TurnSelection(p).normalized() }
func (p taskMessagePayload) selection() TurnSelection {
	return TurnSelection{Agent: p.Agent, Model: p.Model, Effort: p.Effort, FastService: p.FastService, Mode: p.AgentMode}.normalized()
}
func projectDirectVersion(sel TurnSelection, body string) *WorkflowVersion {
	return &WorkflowVersion{WorkflowID: WorkflowBuiltInID, Version: WorkflowBuiltInID, Graph: builtinWorkflowGraph(sel, body)}
}
func sameProjectDirect(sel TurnSelection, body string, v WorkflowVersion) bool {
	return v.WorkflowID == WorkflowBuiltInID && v.Version == WorkflowBuiltInID && WorkflowGraphHash(v.Graph) == WorkflowGraphHash(projectDirectVersion(sel, body).Graph)
}
func checkSelectedProfile(sel TurnSelection, g WorkflowDefinition) error {
	if sel.empty() {
		return nil
	}
	for _, node := range g.Nodes {
		if node.Kind != NodeKindAgent {
			continue
		}
		profile := g.AgentProfileFor(node)
		if (sel.Agent == "" || sel.Agent == profile.Agent) && (sel.Model == "" || normalizeTaskModel(sel.Model) == profile.Model) && (sel.Mode == "" || sel.Mode == profile.Mode) && (sel.FastService == "" || sel.FastService == profile.FastService) && (sel.Effort == "" || sel.Effort == profile.Effort) {
			return nil
		}
		break
	}
	return fmt.Errorf("%w: first agent must use the selected execution profile", ErrProjectActionSubmitInvalid)
}

// Keep selection metadata out of the user text, including during replay.
func projectInstructionSelectionHint(ctx context.Context, store *TaskStore, msg ProjectDialogMessage) string {
	if msg.Origin != ProjectDialogOriginUser || msg.Timeline != "task-instruction" || !strings.HasPrefix(msg.ClientMessageID, "task-instruction:") {
		return ""
	}
	entry, err := store.MessageQueue().GetMessage(ctx, strings.TrimPrefix(msg.ClientMessageID, "task-instruction:"))
	if err != nil || entry.RootID != msg.RootID || "task:"+entry.TaskID != msg.Source || entry.Body != msg.Body || entry.TargetKind != MessageTargetRouter {
		return ""
	}
	payload, err := decodeTaskMessagePayload(entry.PayloadJSON)
	if err != nil || payload.Deferred {
		return ""
	}
	body := ""
	if payload.Source == "managed-chat" {
		body += "\n\n本条原卡指令由受管普通会话转交。转交本身不构成额外审批，按当前项目权限处理。"
	}
	if !payload.selection().empty() {
		profile, _ := json.Marshal(payload.selection())
		body += "\n\n首个 Agent 节点必须保留用户选定的执行配置，空值沿用默认 " + string(profile)
	}
	if payload.WorkflowChoice == CommentWorkflowChoiceDisabled {
		body += "\n\n用户选择普通对话，只允许提交 version_id=" + WorkflowBuiltInID + "。服务端使用原始请求和用户选定的配置运行单个 Agent，不能替换工作流。"
	}
	if payload.WorkflowChoice == CommentWorkflowChoiceSpecified {
		body += "\n\n用户指定工作流版本：" + payload.WorkflowVersionID + "。请使用该版本启动，不能替换成其他工作流或内联图。"
	}
	return body
}

type projectInitialSelection struct {
	Project bool   `json:"project_intake"`
	Input   string `json:"input"`
	Intent  struct {
		projectSelection
		Start            *bool            `json:"start_immediately"`
		Choice           string           `json:"workflow_choice"`
		VersionID        string           `json:"workflow_version_id"`
		InitialMessageID string           `json:"initial_message_id"`
		Snapshot         *WorkflowVersion `json:"workflow_snapshot"`
	} `json:"dispatch_intent"`
}

// A creation constraint ends as soon as the first run exists. Later user
// instructions determine their own execution mode.
func loadProjectInitialSelection(ctx context.Context, store *TaskStore, taskID string) (projectInitialSelection, error) {
	var event projectInitialSelection
	var raw string
	err := store.db.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE task_id=? AND type='task_created' AND NOT EXISTS (SELECT 1 FROM runflows WHERE task_id=?) ORDER BY rowid LIMIT 1`, taskID, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return event, nil
	}
	if err != nil {
		return event, err
	}
	if err = json.Unmarshal([]byte(raw), &event); err != nil {
		return event, fmt.Errorf("%w: invalid task creation intent", ErrProjectActionSubmitInvalid)
	}
	if !event.Project || event.Intent.Choice != CommentWorkflowChoiceDisabled || event.Intent.InitialMessageID == "" {
		return event, nil
	}
	// A deferred instruction may have been edited. Use the released text even
	// after the queue has been consumed, never the obsolete creation text.
	id := event.Intent.InitialMessageID
	msg, err := store.MessageQueue().GetMessage(ctx, id)
	if err == nil && msg.TaskID == taskID && msg.RootID == store.root.ID {
		event.Input = msg.Body
		return event, nil
	}
	if !errors.Is(err, ErrMessageNotFound) {
		return event, ErrProjectActionSubmitInvalid
	}
	err = store.db.QueryRowContext(ctx, `SELECT body FROM project_dialog_messages WHERE root_id=? AND source=? AND client_message_id=? AND timeline='task-instruction' AND origin=?`, store.root.ID, "task:"+taskID, "task-instruction:"+id, ProjectDialogOriginUser).Scan(&event.Input)
	if err != nil {
		return event, fmt.Errorf("%w: released task instruction unavailable", ErrProjectActionSubmitInvalid)
	}
	return event, nil
}
