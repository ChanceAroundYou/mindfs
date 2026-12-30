package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 3a 任务事件投递（G-WTQ）：仅服务内部使用的显式任务事件入口。
// 事件消息与 ProjectInbox 收据同事务落库；收据保持 batch.RequestID 原号，
// 消息以内部来源/时间线标记并通过 task-event:<requestID> 关联。普通 POST 的
// event/背景没有这条内部关联，不进入消费，也不产生用户待答。
const (
	projectTaskEventKind          = "project_task_event"
	projectTaskEventSource        = "task_wake"
	projectTaskEventTimeline      = "task_wake"
	projectTaskEventClientPrefix  = "task-event:"
	projectTaskEventPayloadPrefix = `{"kind":"project_task_event"`
)

type projectTaskEventTarget struct {
	UserID     string `json:"user_id,omitempty"`
	SessionKey string `json:"session_key,omitempty"`
}

type projectTaskEventPayloadEvent struct {
	TaskID    string `json:"task_id"`
	EventID   string `json:"event_id,omitempty"`
	NodeRunID string `json:"node_run_id,omitempty"`
	Summary   string `json:"summary,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Reason    string `json:"reason"`
	// AskID 是 awaiting_user 事件对应的原问题号（Task-306）。
	AskID   string `json:"ask_id,omitempty"`
	Number  int    `json:"number"`
	Phase   string `json:"phase,omitempty"`
	Attempt string `json:"attempt,omitempty"`
	At      string `json:"at,omitempty"`
	Version string `json:"version,omitempty"`
}

type projectTaskEventPayload struct {
	Kind         string                         `json:"kind"`
	RootID       string                         `json:"root_id"`
	ProjectID    string                         `json:"project_id"`
	ContextKey   string                         `json:"context_key"`
	OwnerID      string                         `json:"owner_id"`
	NodeID       string                         `json:"node_id"`
	RootInstance string                         `json:"root_instance"`
	Revision     int64                          `json:"revision"`
	SessionKey   string                         `json:"session_key"`
	Target       projectTaskEventTarget         `json:"target"`
	Events       []projectTaskEventPayloadEvent `json:"events"`
}

type normalizedProjectTaskEventBatch struct {
	RootID    string
	RequestID string
	Target    projectTaskEventTarget
	Events    []projectTaskEventPayloadEvent
}

func projectTaskEventClientMessageID(requestID string) string {
	return projectTaskEventClientPrefix + requestID
}

func projectTaskEventEvidence(messageID string) string {
	return "event:" + messageID
}

// projectTaskEventRequestID 提取显式内部事件的原请求号。只有内部来源、时间线和
// 客户端号前缀同时成立才算内部事件；普通 POST 的 event/背景/旧消息不匹配。
func projectTaskEventRequestID(msg ProjectDialogMessage) (string, bool) {
	if msg.Origin != ProjectDialogOriginEvent || msg.Source != projectTaskEventSource ||
		msg.Timeline != projectTaskEventTimeline ||
		!strings.HasPrefix(msg.ClientMessageID, projectTaskEventClientPrefix) {
		return "", false
	}
	requestID := strings.TrimPrefix(msg.ClientMessageID, projectTaskEventClientPrefix)
	if requestID == "" || strings.TrimSpace(requestID) != requestID {
		return "", false
	}
	return requestID, true
}

func validateProjectTaskEventBinding(b ProjectContext, batchRoot string) error {
	ref := projectref.ProjectRef{
		ProjectID: b.ProjectID, NodeID: b.NodeID, RootID: b.RootID,
		RootInstance: b.RootInstance, Revision: b.Revision,
	}
	if b.RootID == "" || b.ProjectID == "" || b.ContextKey != ProjectMainContextKey ||
		b.OwnerID == "" || b.NodeID == "" || b.RootInstance == "" || b.Revision < 1 ||
		b.TaskID != "" || b.SessionKey == "" ||
		b.SessionKey != RouterSessionKeyForProjectContext(b.ProjectID, b.ContextKey) ||
		b.Ref != ref {
		return fmt.Errorf("%w: complete project main context binding required", ErrProjectInboxTargetMismatch)
	}
	if strings.TrimSpace(batchRoot) != b.RootID {
		return fmt.Errorf("%w: batch root %q differs from binding root %q",
			ErrProjectInboxTargetMismatch, batchRoot, b.RootID)
	}
	return nil
}

func normalizeProjectTaskEventBatch(batch TaskWakeBatch, rootID string) (normalizedProjectTaskEventBatch, error) {
	requestID := strings.TrimSpace(batch.RequestID)
	if requestID == "" {
		return normalizedProjectTaskEventBatch{}, fmt.Errorf("%w: request id required", ErrProjectInboxInvalid)
	}
	if len(batch.Events) == 0 {
		return normalizedProjectTaskEventBatch{}, fmt.Errorf("%w: task wake events required", ErrProjectInboxInvalid)
	}
	out := normalizedProjectTaskEventBatch{
		RootID: rootID, RequestID: requestID,
		Target: projectTaskEventTarget{
			UserID:     strings.TrimSpace(batch.UserID),
			SessionKey: strings.TrimSpace(batch.SessionKey),
		},
		Events: make([]projectTaskEventPayloadEvent, 0, len(batch.Events)),
	}
	for i, ev := range batch.Events {
		entry := projectTaskEventPayloadEvent{
			TaskID:  strings.TrimSpace(ev.TaskID),
			EventID: strings.TrimSpace(ev.EventID), NodeRunID: strings.TrimSpace(ev.NodeRunID), Summary: ev.Summary,
			RunID:  strings.TrimSpace(ev.RunID),
			Reason: strings.TrimSpace(ev.Reason),
			AskID:  strings.TrimSpace(ev.AskID),
			Number: ev.Number,
			Phase:  ev.Phase, Attempt: ev.Attempt, At: ev.At, Version: ev.Version,
		}
		if ev.RootID != "" && ev.RootID != rootID {
			return normalizedProjectTaskEventBatch{}, ErrProjectInboxTargetMismatch
		}
		if entry.TaskID == "" || entry.Reason == "" || entry.Number < 0 {
			return normalizedProjectTaskEventBatch{}, fmt.Errorf(
				"%w: event %d requires task_id, reason and non-negative number", ErrProjectInboxInvalid, i)
		}
		out.Events = append(out.Events, entry)
	}
	return out, nil
}

func projectTaskEventBody(events []projectTaskEventPayloadEvent) string {
	var b strings.Builder
	b.WriteString("项目任务事件")
	for _, ev := range events {
		fmt.Fprintf(&b, "\n- task_id=%s reason=%s number=%d", ev.TaskID, ev.Reason, ev.Number)
		if ev.RunID != "" {
			fmt.Fprintf(&b, " run_id=%s", ev.RunID)
		}
		if ev.AskID != "" {
			fmt.Fprintf(&b, " ask_id=%s", ev.AskID)
		}
		if ev.EventID != "" {
			fmt.Fprintf(&b, " event_id=%s", ev.EventID)
		}
		if ev.NodeRunID != "" {
			fmt.Fprintf(&b, " node_run_id=%s", ev.NodeRunID)
		}
		if ev.Summary != "" {
			fmt.Fprintf(&b, " evidence=%s", ev.Summary)
		}
		if ev.Phase != "" {
			fmt.Fprintf(&b, " phase=%s attempt=%s at=%s", ev.Phase, ev.Attempt, ev.At)
		}
	}
	return b.String()
}

func buildProjectTaskEventPayload(binding ProjectContext, batch normalizedProjectTaskEventBatch) (string, string, error) {
	payload := projectTaskEventPayload{
		Kind: projectTaskEventKind, RootID: binding.RootID, ProjectID: binding.ProjectID,
		ContextKey: binding.ContextKey, OwnerID: binding.OwnerID, NodeID: binding.NodeID,
		RootInstance: binding.RootInstance, Revision: binding.Revision,
		SessionKey: binding.SessionKey, Target: batch.Target, Events: batch.Events,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", fmt.Errorf("project dialog: marshal task event payload: %w", err)
	}
	if !strings.HasPrefix(string(raw), projectTaskEventPayloadPrefix) {
		return "", "", errors.New("project dialog: task event payload prefix drift")
	}
	return string(raw), projectTaskEventBody(batch.Events), nil
}

func parseProjectTaskEventPayload(raw string) (projectTaskEventPayload, error) {
	if !strings.HasPrefix(raw, projectTaskEventPayloadPrefix) {
		return projectTaskEventPayload{}, fmt.Errorf("%w: not a project task event payload", ErrProjectInboxTargetMismatch)
	}
	var payload projectTaskEventPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return projectTaskEventPayload{}, fmt.Errorf("%w: decode task event payload: %v", ErrProjectInboxInvalid, err)
	}
	if payload.Kind != projectTaskEventKind || payload.RootID == "" || payload.ProjectID == "" ||
		payload.ContextKey != ProjectMainContextKey || payload.OwnerID == "" ||
		payload.NodeID == "" || payload.RootInstance == "" || payload.Revision < 1 ||
		payload.SessionKey == "" ||
		payload.SessionKey != RouterSessionKeyForProjectContext(payload.ProjectID, payload.ContextKey) ||
		len(payload.Events) == 0 {
		return projectTaskEventPayload{}, fmt.Errorf("%w: incomplete project task event payload", ErrProjectInboxTargetMismatch)
	}
	for i, ev := range payload.Events {
		if ev.TaskID == "" || strings.TrimSpace(ev.TaskID) != ev.TaskID ||
			ev.Reason == "" || strings.TrimSpace(ev.Reason) != ev.Reason ||
			strings.TrimSpace(ev.RunID) != ev.RunID || ev.Number < 0 {
			return projectTaskEventPayload{}, fmt.Errorf(
				"%w: invalid project task event payload entry %d", ErrProjectInboxTargetMismatch, i)
		}
	}
	return payload, nil
}

func projectTaskEventReceiptMatches(row projectInboxRow, msg ProjectDialogMessage) error {
	requestID, ok := projectTaskEventRequestID(msg)
	if !ok {
		return fmt.Errorf("%w: message is not an explicit internal task event", ErrProjectInboxTargetMismatch)
	}
	r := row.receipt
	if r.RequestID != requestID || r.RootID != msg.RootID || r.ProjectID != msg.ProjectID ||
		r.TaskID != "" || r.SessionKey == "" || row.body != msg.Body {
		return fmt.Errorf("%w: task event receipt %s does not match message %s",
			ErrProjectInboxTargetMismatch, requestID, msg.ID)
	}
	payload, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		return err
	}
	if payload.RootID != msg.RootID || payload.ProjectID != msg.ProjectID ||
		payload.ContextKey != msg.ContextKey || payload.OwnerID != msg.OwnerID ||
		payload.SessionKey != r.SessionKey || payload.Revision != r.BindingVersion ||
		projectTaskEventBody(payload.Events) != msg.Body {
		return fmt.Errorf("%w: task event receipt %s payload target differs from message %s",
			ErrProjectInboxTargetMismatch, requestID, msg.ID)
	}
	return nil
}

// PostProjectTaskEvent 仅服务内部：校验主上下文全部绑定与同根，把一批任务事件
// 按 batch.RequestID 幂等落为项目主对话事件消息，并与 received 收据同事务提交。
// 事件不写用户待答；只有显式内部来源的事件会被 dispatcher 认领和消费。
func (s *Service) PostProjectTaskEvent(ctx context.Context, binding ProjectContext, batch TaskWakeBatch) (ProjectDialogMessage, bool, error) {
	return s.postProjectTaskEvent(ctx, binding, batch, nil)
}

func (s *Service) postProjectTaskEvent(ctx context.Context, binding ProjectContext, batch TaskWakeBatch, check func(*sql.Tx) error) (ProjectDialogMessage, bool, error) {
	if s == nil {
		return ProjectDialogMessage{}, false, errors.New("kanban service not initialized")
	}
	if err := validateProjectTaskEventBinding(binding, batch.RootID); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	normalized, err := normalizeProjectTaskEventBatch(batch, binding.RootID)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	store, err := s.taskStore(binding.RootID)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	inbox := store.ProjectInbox()
	if err := inbox.ensureSchema(); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	payloadJSON, body, err := buildProjectTaskEventPayload(binding, normalized)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	clientMessageID := projectTaskEventClientMessageID(normalized.RequestID)

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	defer tx.Rollback()
	current, ok, err := lookupProjectContext(ctx, tx, binding.RootID, binding.ProjectID, binding.ContextKey)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if !ok || current != binding {
		return ProjectDialogMessage{}, false, ErrProjectInboxTargetMismatch
	}
	if check != nil {
		if err := check(tx); err != nil {
			return ProjectDialogMessage{}, false, err
		}
	}
	_, created, err := inbox.WithTx(tx).Receive(ctx, ProjectInboxRequest{
		RequestID: normalized.RequestID,
		Scope: ProjectInboxScope{
			RootID: binding.RootID, ProjectID: binding.ProjectID,
			SessionKey: binding.SessionKey, TaskID: "",
		},
		Body: body, PayloadJSON: payloadJSON, BindingVersion: binding.Revision,
	})
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if !created {
		msg, loadErr := loadProjectTaskEventReplayMessage(ctx, tx, binding,
			clientMessageID, normalized.RequestID, body)
		if loadErr != nil {
			return ProjectDialogMessage{}, false, loadErr
		}
		return msg, false, nil
	}
	existing, err := findExistingProjectDialogMessage(ctx, tx, binding.RootID,
		binding.ProjectID, binding.ContextKey, clientMessageID, "")
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if existing != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf(
			"%w: task event client message id %q already exists", ErrProjectInboxConflict, clientMessageID)
	}
	msgID := newID("pmsg")
	replyID := "dialog:" + msgID
	var seq int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(seq), 0) + 1 FROM project_dialog_messages
WHERE root_id = ? AND project_id = ? AND context_key = ?`,
		binding.RootID, binding.ProjectID, binding.ContextKey).Scan(&seq); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: next seq: %w", err)
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_dialog_messages (
  id, root_id, project_id, context_key, owner_id, seq, reply_id, reply_to_id,
  client_message_id, body, origin, source, timeline, attachments_json, state, created_at
) VALUES (?,?,?,?,?,?,?,'',?,?,?,?,?,'[]','recorded',?)`,
		msgID, binding.RootID, binding.ProjectID, binding.ContextKey, binding.OwnerID, seq,
		replyID, clientMessageID, body, ProjectDialogOriginEvent,
		projectTaskEventSource, projectTaskEventTimeline, formatProjectTime(now)); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: insert task event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_dialog_context_state (
  root_id, project_id, context_key, business_opened, technical_generation, updated_at
) VALUES (?, ?, ?, 0, 0, ?)
ON CONFLICT(root_id, project_id, context_key) DO NOTHING`,
		binding.RootID, binding.ProjectID, binding.ContextKey, formatProjectTime(now)); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: event state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: commit task event: %w", err)
	}
	msg := ProjectDialogMessage{
		ID: msgID, RootID: binding.RootID, ProjectID: binding.ProjectID,
		ContextKey: binding.ContextKey, OwnerID: binding.OwnerID, Sequence: seq,
		ReplyID: replyID, ClientMessageID: clientMessageID, Body: body,
		Origin: ProjectDialogOriginEvent, Source: projectTaskEventSource,
		Timeline: projectTaskEventTimeline, Attachments: []ProjectDialogAttachment{},
		State: "recorded", CreatedAt: now,
	}
	s.notifyProjectDialog(msg.RootID, msg.ProjectID, msg.ContextKey)
	return msg, true, nil
}

func loadProjectTaskEventReplayMessage(ctx context.Context, tx *sql.Tx, binding ProjectContext,
	clientMessageID, requestID, body string) (ProjectDialogMessage, error) {
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+`
 WHERE root_id = ? AND project_id = ? AND context_key = ? AND client_message_id = ?`,
		binding.RootID, binding.ProjectID, binding.ContextKey, clientMessageID))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDialogMessage{}, fmt.Errorf(
			"project dialog: task event receipt %s has no stored message", requestID)
	}
	if err != nil {
		return ProjectDialogMessage{}, fmt.Errorf("project dialog: load task event replay: %w", err)
	}
	if msg.RootID != binding.RootID || msg.ProjectID != binding.ProjectID ||
		msg.ContextKey != binding.ContextKey || msg.OwnerID != binding.OwnerID ||
		msg.Origin != ProjectDialogOriginEvent || msg.Source != projectTaskEventSource ||
		msg.Timeline != projectTaskEventTimeline || msg.ClientMessageID != clientMessageID ||
		msg.Body != body {
		return ProjectDialogMessage{}, fmt.Errorf("%w: task event replay message %s differs from request",
			ErrProjectInboxConflict, msg.ID)
	}
	row, err := loadProjectInboxRow(ctx, tx, requestID)
	if err != nil {
		return ProjectDialogMessage{}, err
	}
	if err := projectTaskEventBindingMatches(row, msg, binding); err != nil {
		return ProjectDialogMessage{}, err
	}
	if row.receipt.RootID != binding.RootID || row.receipt.ProjectID != binding.ProjectID ||
		row.receipt.SessionKey != binding.SessionKey || row.receipt.TaskID != "" ||
		row.receipt.BindingVersion != binding.Revision {
		return ProjectDialogMessage{}, fmt.Errorf("%w: task event replay target differs from binding",
			ErrProjectInboxTargetMismatch)
	}
	return msg, nil
}

func (s *Service) verifyProjectTaskEventReceipt(ctx context.Context, msg ProjectDialogMessage, requestID string) error {
	store, err := s.taskStore(msg.RootID)
	if err != nil {
		return err
	}
	row, err := loadProjectInboxRow(ctx, store.db, requestID)
	if err != nil {
		return fmt.Errorf("project dialog: load task event receipt: %w", err)
	}
	return projectTaskEventReceiptMatches(row, msg)
}

func validateProjectTaskEventTurn(binding ProjectContext, msg ProjectDialogMessage, out ProjectContextRunResult) error {
	turn := out.Turn
	if turn == nil || out.Context != binding || turn.TurnID != "dialog:"+msg.ID ||
		turn.RootID != binding.RootID || turn.ProjectID != binding.ProjectID ||
		turn.ContextKey != binding.ContextKey || turn.OwnerID != binding.OwnerID ||
		turn.SessionKey != binding.SessionKey || turn.TaskID != "" || turn.Ref != binding.Ref {
		return fmt.Errorf("%w: task event turn does not match binding/message", ErrProjectInboxTargetMismatch)
	}
	return nil
}

// confirmProjectTaskEventProcessed 只在 dispatcher 拿到真实返回结果后调用：同一
// 事务内重新核实权威绑定、回合身份、收据目标与事件载荷，再把原请求号记 processed。
func confirmProjectTaskEventProcessed(ctx context.Context, store *TaskStore, binding ProjectContext,
	msg ProjectDialogMessage, out ProjectContextRunResult) error {
	return retryDialogReceipt(ctx, func() error { return confirmProjectTaskEventProcessedOnce(ctx, store, binding, msg, out) })
}

func confirmProjectTaskEventProcessedOnce(ctx context.Context, store *TaskStore, binding ProjectContext,
	msg ProjectDialogMessage, out ProjectContextRunResult) error {
	requestID, ok := projectTaskEventRequestID(msg)
	if !ok {
		return fmt.Errorf("%w: message is not an explicit internal task event", ErrProjectInboxTargetMismatch)
	}
	if err := validateProjectTaskEventTurn(binding, msg, out); err != nil {
		return err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, found, err := lookupProjectContext(ctx, tx, binding.RootID, binding.ProjectID, binding.ContextKey)
	if err != nil {
		return err
	}
	if !found || current != binding {
		return ErrProjectInboxTargetMismatch
	}
	row, err := loadProjectInboxRow(ctx, tx, requestID)
	if err != nil {
		return err
	}
	if err := projectTaskEventBindingMatches(row, msg, binding); err != nil {
		return err
	}
	r := row.receipt
	if r.RootID != binding.RootID || r.ProjectID != binding.ProjectID ||
		r.SessionKey != binding.SessionKey || r.TaskID != "" ||
		r.BindingVersion != binding.Revision {
		return fmt.Errorf("%w: task event receipt %s target differs from binding",
			ErrProjectInboxTargetMismatch, requestID)
	}
	turnID := out.Turn.TurnID
	evidence := projectTaskEventEvidence(msg.ID)
	switch r.State {
	case ProjectInboxRevoked:
		return fmt.Errorf("%w: %s", ErrProjectInboxRevoked, requestID)
	case ProjectInboxProcessed:
		if r.TurnID == turnID && r.ProcessEvidence == evidence {
			return nil
		}
		return fmt.Errorf("project dialog: task event %s processed with unexpected turn/evidence", msg.ID)
	case ProjectInboxConsumed:
	case ProjectInboxReceived:
		return fmt.Errorf("%w: %s", ErrProjectInboxNotConsumed, requestID)
	default:
		return fmt.Errorf("%w: unknown inbox state %q", ErrProjectInboxInvalid, r.State)
	}
	if r.TurnID != turnID {
		return fmt.Errorf("%w: task event receipt turn %q differs from turn %q",
			ErrProjectInboxTargetMismatch, r.TurnID, turnID)
	}
	if _, _, err := store.ProjectInbox().WithTx(tx).ConfirmProcessed(ctx,
		ProjectInboxProcessRequest{RequestID: requestID, Evidence: evidence}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("project dialog: commit task event processed: %w", err)
	}
	return nil
}
