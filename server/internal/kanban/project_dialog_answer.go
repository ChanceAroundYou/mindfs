package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// commitProjectDialogAnswer 只确认已消费的用户回合。保存答复不代表已展示给用户。
func commitProjectDialogAnswer(ctx context.Context, store *TaskStore, msg ProjectDialogMessage, text string) error {
	if store == nil || store.db == nil || msg.Origin != ProjectDialogOriginUser || strings.TrimSpace(text) == "" {
		return errors.New("project dialog: user message and nonblank answer required")
	}
	inbox := store.ProjectInbox()
	return inbox.runTx(ctx, func(tx *sql.Tx) error {
		requestID := projectDialogInboxRequestID(msg.ID)
		row, err := loadProjectInboxRow(ctx, tx, requestID)
		if err != nil {
			return err
		}
		r := row.receipt
		if r.State == ProjectInboxRevoked {
			return ErrProjectInboxRevoked
		}
		if r.State != ProjectInboxConsumed && r.State != ProjectInboxProcessed {
			return ErrProjectInboxNotConsumed
		}
		if r.TurnID != requestID || r.RootID != msg.RootID || r.ProjectID != msg.ProjectID || r.TaskID != "" ||
			r.SessionKey == "" || row.body != msg.Body {
			return ErrProjectInboxTargetMismatch
		}
		// 在同一快照内核对消息来源与当前绑定，拒绝旧会话的迟到结果。
		var session string
		var revision int64
		err = tx.QueryRowContext(ctx, `
SELECT c.session_key,c.revision
FROM project_dialog_messages m JOIN project_contexts c
  ON c.project_id=m.project_id AND c.root_id=m.root_id AND c.context_key=m.context_key
WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.id=?
  AND m.origin=? AND m.reply_id=? AND m.body=? AND m.source=? AND m.owner_id=?
  AND c.owner_id=m.owner_id AND c.task_id=''`,
			msg.RootID, msg.ProjectID, msg.ContextKey, msg.ID, msg.Origin, msg.ReplyID, msg.Body, msg.Source, msg.OwnerID).Scan(&session, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProjectInboxTargetMismatch
		}
		if err != nil {
			return fmt.Errorf("project dialog: verify answer target: %w", err)
		}
		if session != r.SessionKey || revision != r.BindingVersion {
			return ErrProjectInboxTargetMismatch
		}

		reply := RouterReplyRecord{
			RootID: msg.RootID, ScopeKey: projectDialogScopeKey(msg.ProjectID, msg.ContextKey),
			ReplyID: "answer:" + msg.ID, TurnID: requestID, TurnKind: RouterReplyTurnUser,
			MessageID: msg.ID, ReplyToID: msg.ReplyID, Body: text, Kind: string(RouterActionSay),
		}
		if r.State == ProjectInboxProcessed {
			// 重传只查证据，不补造已处理结果，也不回退投影状态。
			got, found, err := findRouterReply(ctx, tx, reply.RootID, reply.ScopeKey, reply.ReplyID)
			if err != nil {
				return err
			}
			if !found || r.ProcessEvidence != reply.ReplyID || got.TurnID != reply.TurnID ||
				got.MessageID != msg.ID || got.ReplyToID != msg.ReplyID || got.TurnKind != reply.TurnKind || got.Body != text {
				return ErrProjectInboxConflict
			}
			return nil
		}
		if _, created, err := recordRouterReply(ctx, tx, reply); err != nil {
			return err
		} else if !created {
			return ErrProjectInboxConflict
		}
		changed, err := markRouterPendingAnswered(ctx, tx, msg.RootID, reply.ScopeKey, msg.ID, reply.ReplyID)
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("project dialog: no matching pending input")
		}
		_, changed, err = inbox.WithTx(tx).ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: requestID, Evidence: reply.ReplyID})
		if err != nil {
			return err
		}
		if !changed {
			return ErrProjectInboxConflict
		}
		return nil
	})
}
