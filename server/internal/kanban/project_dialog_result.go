package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Project Router 2b（G-WTQ）：按消息 ID 只读回原回合的答复结果。
//
// 阶段来自 3a 收件收据（received/consumed/processed/revoked），正文只来自答复
// 投影行。二者与权威项目上下文、原文、待答身份必须在同一个数据库快照内对得上
// 才给出正文：原回合（receipt.turn_id = dialog:<消息号>）、原消息（收据 body 与
// 库中原文一致）、reply_to（答复的 reply_to_id 是该消息的 dialog 标识）、
// answer:消息号（收据 process_evidence 指向该答复行）与处理证据缺一即不出正文。
// 精确按 messageID 查，不按正文或最近消息猜；received/consumed 只给阶段；
// 撤权、跨项目、旧绑定、伪证据或缺失都明确报错且不返回正文。本方法只读：
// 不调模型，不改收据、待答与答复投影状态。

var (
	ErrProjectDialogResultInvalid         = errors.New("project dialog: invalid result request")
	ErrProjectDialogResultNotFound        = errors.New("project dialog: result not found")
	ErrProjectDialogResultTargetMismatch  = errors.New("project dialog: result target mismatch")
	ErrProjectDialogResultEvidenceMissing = errors.New("project dialog: process evidence missing")
)

// ProjectDialogResult 是一条项目对话消息的只读结果。Body 只在 processed 且
// 证据全部对上时非空；出错时 Body/ReplyID 恒空。
type ProjectDialogResult struct {
	MessageID string            `json:"message_id"`
	State     ProjectInboxState `json:"state,omitempty"`
	ReplyID   string            `json:"reply_id,omitempty"`
	Body      string            `json:"body,omitempty"`
}

func (s *Service) ProjectDialogResult(ctx context.Context, binding ProjectContext, messageID string) (ProjectDialogResult, error) {
	id := strings.TrimSpace(messageID)
	if s == nil {
		return ProjectDialogResult{}, errors.New("kanban service not initialized")
	}
	if id == "" {
		return ProjectDialogResult{}, fmt.Errorf("%w: message id required", ErrProjectDialogResultInvalid)
	}
	rootID := strings.TrimSpace(binding.RootID)
	projectID := strings.TrimSpace(binding.ProjectID)
	if rootID == "" || projectID == "" || strings.TrimSpace(binding.ContextKey) == "" {
		return ProjectDialogResult{}, fmt.Errorf("%w: authoritative project context required", ErrProjectDialogResultInvalid)
	}
	contextKey, err := normalizeProjectContextKey(strings.TrimSpace(binding.ContextKey))
	if err != nil {
		return ProjectDialogResult{}, err
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectDialogResult{}, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return ProjectDialogResult{}, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return ProjectDialogResult{}, err
	}
	if err := routerReplyLedgerForDB(store.db).ensureSchema(ctx); err != nil {
		return ProjectDialogResult{}, err
	}
	inbox := store.ProjectInbox()
	if err := inbox.ensureSchema(); err != nil {
		return ProjectDialogResult{}, err
	}
	target := ProjectContext{RootID: rootID, ProjectID: projectID, ContextKey: contextKey,
		SessionKey: strings.TrimSpace(binding.SessionKey), Revision: binding.Revision}
	out := ProjectDialogResult{MessageID: id}
	err = inbox.runTx(ctx, func(tx *sql.Tx) error {
		return s.loadProjectDialogResult(ctx, tx, target, &out)
	})
	return out, err
}

// loadProjectDialogResult 在同一事务快照内核实上下文、原文、收据与答复身份。
// out 由调用方持有：只在最后一步写入 ReplyID/Body，出错时保持零值。
func (s *Service) loadProjectDialogResult(ctx context.Context, tx *sql.Tx, target ProjectContext,
	out *ProjectDialogResult) error {
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx,
		projectDialogSelect+` WHERE id = ?`, strings.TrimSpace(out.MessageID)))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrProjectDialogResultNotFound, out.MessageID)
	}
	if err != nil {
		return fmt.Errorf("project dialog: load stored message: %w", err)
	}
	if msg.Origin != ProjectDialogOriginUser {
		// 非用户来源没有用户收件收据，不能按正文猜成一条待答消息。
		return fmt.Errorf("%w: %s is not a user message", ErrProjectDialogResultNotFound, out.MessageID)
	}
	if msg.RootID != target.RootID || msg.ProjectID != target.ProjectID || msg.ContextKey != target.ContextKey {
		return fmt.Errorf("%w: %s belongs to another project context", ErrProjectDialogResultTargetMismatch, out.MessageID)
	}
	var owner, session string
	var revision int64
	err = tx.QueryRowContext(ctx, `
SELECT owner_id, session_key, revision FROM project_contexts
WHERE root_id = ? AND project_id = ? AND context_key = ?`,
		target.RootID, target.ProjectID, target.ContextKey).Scan(&owner, &session, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s project context is no longer bound", ErrProjectDialogResultTargetMismatch, out.MessageID)
	}
	if err != nil {
		return fmt.Errorf("project dialog: read project context: %w", err)
	}
	if msg.OwnerID != owner || session == "" || session != target.SessionKey || revision != target.Revision {
		return fmt.Errorf("%w: %s binding superseded (session=%q revision=%d)",
			ErrProjectDialogResultTargetMismatch, out.MessageID, session, revision)
	}
	requestID := projectDialogInboxRequestID(msg.ID)
	row, err := loadProjectInboxRow(ctx, tx, requestID)
	if errors.Is(err, ErrProjectInboxNotFound) {
		return fmt.Errorf("%w: %s has no inbox receipt", ErrProjectDialogResultNotFound, out.MessageID)
	}
	if err != nil {
		return err
	}
	r := row.receipt
	if r.RootID != msg.RootID || r.ProjectID != msg.ProjectID || r.SessionKey != session ||
		r.BindingVersion != revision || r.TaskID != "" || row.body != msg.Body {
		return fmt.Errorf("%w: %s receipt does not match the stored message", ErrProjectDialogResultTargetMismatch, out.MessageID)
	}
	out.State = r.State
	switch r.State {
	case ProjectInboxReceived, ProjectInboxConsumed:
		// 未处理完的消息只报阶段，绝不给正文。
		return nil
	case ProjectInboxRevoked:
		return fmt.Errorf("%w: %s", ErrProjectInboxRevoked, requestID)
	case ProjectInboxProcessed:
	default:
		return fmt.Errorf("%w: unknown inbox state %q", ErrProjectDialogResultInvalid, r.State)
	}
	if r.TurnID != requestID || r.ProcessEvidence == "" {
		return fmt.Errorf("%w: %s turn %q has no answer evidence", ErrProjectDialogResultEvidenceMissing, out.MessageID, r.TurnID)
	}
	reply, found, err := findRouterReply(ctx, tx, msg.RootID,
		projectDialogScopeKey(msg.ProjectID, msg.ContextKey), r.ProcessEvidence)
	if err != nil {
		return err
	}
	if !found || reply.ReplyID != "answer:"+msg.ID || reply.TurnID != requestID || reply.MessageID != msg.ID ||
		reply.ReplyToID != msg.ReplyID || reply.TurnKind != RouterReplyTurnUser ||
		strings.TrimSpace(reply.Body) == "" {
		return fmt.Errorf("%w: %s evidence %s is not the answer of this message",
			ErrProjectDialogResultEvidenceMissing, out.MessageID, r.ProcessEvidence)
	}
	out.ReplyID = reply.ReplyID
	out.Body = reply.Body
	return nil
}
