package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Project Router 2b（G-WTQ）：按消息 ID 只读回原回合的答复结果。
//
// 阶段来自 3a 收件收据（received/consumed/processed/revoked），正文只来自答复
// 投影行。二者与权威项目上下文、原文、待答身份必须在同一个数据库快照内对得上
// 才给出正文：原回合（receipt.turn_id = dialog:<消息号>）、原消息（收据 body 与
// 库中原文一致）、reply_to（答复的 reply_to_id 是该消息的 dialog 标识）、
// answer:消息号（收据 process_evidence 指向该答复行）与处理证据缺一即不出正文。
// 精确按 messageID 查，不按正文或最近消息猜；received 只给阶段，consumed 可附启动证据。
// 撤权、跨项目、旧绑定、伪证据或缺失都明确报错且不返回正文。本方法只读：
// 不调模型，不改收据、待答与答复投影状态。

var (
	ErrProjectDialogResultInvalid         = errors.New("project dialog: invalid result request")
	ErrProjectDialogResultNotFound        = errors.New("project dialog: result not found")
	ErrProjectDialogResultTargetMismatch  = errors.New("project dialog: result target mismatch")
	ErrProjectDialogResultEvidenceMissing = errors.New("project dialog: process evidence missing")
)

// ProjectDialogActionFact 只记载已核实的动作和启动证据，不能据此判断执行是否完成。
type ProjectDialogActionFact struct {
	ActionID string `json:"action_id"`
	ActionNo int    `json:"action_no"`
	Started  bool   `json:"started"`
	RunID    string `json:"run_id,omitempty"`
}

// ProjectDialogResult 只在 processed 的答复证据全部匹配时返回正文。
type ProjectDialogResult struct {
	Actions     []ProjectDialogActionFact `json:"actions,omitempty"`
	stopped     bool
	failureCode string
	consumedAt  time.Time
	answeredAt  string
	MessageID   string            `json:"message_id"`
	State       ProjectInboxState `json:"state,omitempty"`
	ReplyID     string            `json:"reply_id,omitempty"`
	Body        string            `json:"body,omitempty"`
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
	binding.RootID, binding.ProjectID, binding.ContextKey = rootID, projectID, contextKey
	out := ProjectDialogResult{MessageID: id}
	err = inbox.runTx(ctx, func(tx *sql.Tx) error {
		out = ProjectDialogResult{MessageID: id}
		return s.readProjectDialogResult(ctx, tx, binding, &out, true)
	})
	if err != nil {
		out.ReplyID, out.Body, out.Actions = "", "", nil
	}
	return out, err
}

// loadProjectDialogResult 在同一事务快照内核实上下文、原文、收据与答复身份。
// out 由调用方持有：只在最后一步写入 ReplyID/Body，出错时保持零值。
func (s *Service) loadProjectDialogResult(ctx context.Context, tx *sql.Tx, target ProjectContext,
	out *ProjectDialogResult) error {
	// Stop and history only need the message state. Keep their queries
	// independent of the action and launch ledgers.
	return s.readProjectDialogResult(ctx, tx, target, out, false)
}

func (s *Service) readProjectDialogResult(ctx context.Context, tx *sql.Tx, target ProjectContext,
	out *ProjectDialogResult, includeActions bool) error {
	return readProjectAnswerLedger(ctx, tx, target, out, includeActions)
}

func readProjectAnswerLedger(ctx context.Context, tx *sql.Tx, target ProjectContext, out *ProjectDialogResult, includeActions bool) error {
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
	current, ok, err := lookupProjectContext(ctx, tx, target.RootID, target.ProjectID, target.ContextKey)
	if err != nil {
		return err
	}
	if !ok || current != target || current.TaskID != "" || msg.OwnerID != current.OwnerID ||
		current.SessionKey != RouterSessionKeyForProjectContext(msg.ProjectID, msg.ContextKey) {
		return ErrProjectDialogResultTargetMismatch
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
	if r.RootID != msg.RootID || r.ProjectID != msg.ProjectID || r.SessionKey != current.SessionKey ||
		r.BindingVersion != current.Revision || r.TaskID != "" || row.body != msg.Body {
		return fmt.Errorf("%w: %s receipt does not match the stored message", ErrProjectDialogResultTargetMismatch, out.MessageID)
	}
	out.State = r.State
	out.consumedAt = r.ConsumedAt
	switch r.State {
	case ProjectInboxReceived:
		return nil
	case ProjectInboxConsumed:
		if msg.State == dialogProviderUnavailable && r.TurnID == requestID && workspaceTaskRequest(msg) {
			out.failureCode = msg.State
		}
		if !includeActions {
			return nil
		}
		if r.TurnID != requestID {
			return fmt.Errorf("%w: %s turn identity differs", ErrProjectDialogResultEvidenceMissing, msg.ID)
		}
		return loadProjectDialogActionFacts(ctx, tx, current, msg, out)
	case ProjectInboxRevoked:
		out.stopped = r.RevokeReason == projectDialogUserStop
		if r.TurnID == requestID && workspaceTaskRequest(msg) {
			out.failureCode = dialogFailureCode(r.RevokeReason)
		}
		return fmt.Errorf("%w: %s", ErrProjectInboxRevoked, requestID)
	case ProjectInboxProcessed:
	default:
		return fmt.Errorf("%w: unknown inbox state %q", ErrProjectDialogResultInvalid, r.State)
	}
	if r.TurnID != requestID || r.ProcessEvidence != "answer:"+msg.ID {
		return fmt.Errorf("%w: %s turn %q has no answer evidence", ErrProjectDialogResultEvidenceMissing, out.MessageID, r.TurnID)
	}
	reply, found, err := findRouterReply(ctx, tx, msg.RootID,
		projectDialogScopeKey(msg.ProjectID, msg.ContextKey), r.ProcessEvidence)
	if err != nil {
		return err
	}
	if !found || reply.ReplyID != "answer:"+msg.ID || reply.TurnID != requestID || reply.MessageID != msg.ID ||
		reply.ReplyToID != msg.ReplyID || reply.TurnKind != RouterReplyTurnUser || reply.Kind != string(RouterActionSay) ||
		strings.TrimSpace(reply.Body) == "" {
		return fmt.Errorf("%w: %s evidence %s is not the answer of this message",
			ErrProjectDialogResultEvidenceMissing, out.MessageID, r.ProcessEvidence)
	}
	out.ReplyID = reply.ReplyID
	out.Body = reply.Body
	if !r.ProcessedAt.IsZero() {
		out.answeredAt = r.ProcessedAt.UTC().Format(time.RFC3339Nano)
	}
	return nil
}

// loadProjectDialogActionFacts 只投影属于原回合和当前绑定的已登记动作。
// started 是启动证据，不代表工作流或对话回合完成。
func loadProjectDialogActionFacts(ctx context.Context, tx *sql.Tx, c ProjectContext, msg ProjectDialogMessage, out *ProjectDialogResult) error {
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('project_responsibility_records','project_authorized_actions')`).Scan(&exists); err != nil {
		return err
	}
	if exists != 2 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.action_id,r.action_no,r.task_id,r.payload_json FROM project_authorized_actions a
 CROSS JOIN project_responsibility_records r
 WHERE r.action_id=a.action_id AND a.project_id=? AND a.node_id=? AND a.root_id=? AND a.root_instance=? AND a.revision=? AND a.scope=?
 AND r.root_id=? AND r.project_id=? AND CASE WHEN json_valid(r.payload_json) THEN json_extract(r.payload_json,'$.decision_id') = ? || r.action_no ELSE 0 END ORDER BY r.action_no`, c.ProjectID, c.NodeID, c.RootID, c.RootInstance, c.Revision, projectActionScopeStartWorkflow, c.RootID, c.ProjectID, projectDialogInboxRequestID(msg.ID)+":action:")
	if err != nil {
		return fmt.Errorf("project dialog: query action facts: %w", err)
	}
	type candidate struct {
		id, task, raw string
		no            int
	}
	var candidates []candidate
	for rows.Next() {
		var v candidate
		if err := rows.Scan(&v.id, &v.no, &v.task, &v.raw); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, v)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var launchTable int
	if len(candidates) > 0 {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='router_launch_effects'`).Scan(&launchTable); err != nil {
			return err
		}
	}
	for _, v := range candidates {
		var p projectActionSubmitPayload
		if err := json.Unmarshal([]byte(v.raw), &p); err != nil {
			return fmt.Errorf("project dialog: decode action fact: %w", err)
		}
		decision := projectDialogInboxRequestID(msg.ID) + ":action:" + strconv.Itoa(v.no)
		if v.no < 0 || p.RootID != c.RootID || p.ProjectID != c.ProjectID || p.ContextKey != c.ContextKey ||
			p.DecisionID != decision || p.ActionSeq != v.no || p.TaskID != v.task || p.BindingGeneration != c.Revision {
			continue
		}
		expectedID := DeriveProjectActionSubmitID(ProjectActionSubmitRequest{RootID: c.RootID, ProjectID: c.ProjectID, ContextKey: c.ContextKey, DecisionID: decision, ActionSeq: v.no})
		if v.id != expectedID {
			continue
		}
		fact := ProjectDialogActionFact{ActionID: v.id, ActionNo: v.no}
		var started int
		var kind, run string
		err := sql.ErrNoRows
		if launchTable != 0 {
			err = tx.QueryRowContext(ctx, `SELECT kind,started,run_id FROM router_launch_effects WHERE decision_id=? AND seq=0`, v.id).Scan(&kind, &started, &run)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("project dialog: query launch fact: %w", err)
		}
		if err == nil && kind == string(RouterActionRunWorkflow) && started == 1 && run != "" {
			fact.Started = true
			fact.RunID = run
		}
		out.Actions = append(out.Actions, fact)
	}
	return nil
}
