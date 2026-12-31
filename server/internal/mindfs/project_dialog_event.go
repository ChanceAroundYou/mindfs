package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PostProjectTaskEvent 仅服务内部：校验主上下文全部绑定与同根，把一批任务事件
// 按 batch.RequestID 幂等落为项目主对话事件消息，并与 received 收据同事务提交。
// 事件不写用户待答；只有显式内部来源的事件会被 dispatcher 认领和消费。
func (s *Service) PostProjectTaskEvent(ctx context.Context, binding ProjectContext, batch TaskWakeBatch) (ProjectDialogMessage, bool, error) {
	return s.postProjectTaskEvent(ctx, binding, batch, nil)
}

func (s *Service) postProjectTaskEvent(ctx context.Context, binding ProjectContext, batch TaskWakeBatch, check func(*sql.Tx) error) (ProjectDialogMessage, bool, error) {
	if s == nil {
		return ProjectDialogMessage{}, false, errors.New("mindfs service not initialized")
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
