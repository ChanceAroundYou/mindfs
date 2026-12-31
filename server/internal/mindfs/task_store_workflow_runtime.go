package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Runtime transitions are deliberately separate from FinishRunflowNode:
// cancellation must be able to stop a row that never started (queued), and
// restart recovery must put a started-but-not-delivered row back into queued
// without inventing a terminal outcome. Every transition is one transaction
// with its typed ledger event.

func (s *TaskStore) RunflowNodeByID(ctx context.Context, id string) (RunflowNode, error) {
	node, err := scanRunflowNode(s.db.QueryRowContext(ctx,
		`SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return RunflowNode{}, ErrRunflowNodeNotFound
	}
	if err != nil {
		return RunflowNode{}, err
	}
	return *node, nil
}

func (s *TaskStore) WorkflowNodeHasSession(ctx context.Context, runID, nodeID, sessionKey string) (bool, error) {
	return workflowNodeHasSession(ctx, s.db, runID, nodeID, sessionKey)
}

func workflowNodeHasSession(ctx context.Context, q queryRower, runID, nodeID, sessionKey string) (bool, error) {
	var count int
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM runflow_nodes WHERE run_id=?1 AND node_id=?2 AND session_key=?3
 UNION ALL SELECT 1 FROM runflow_events WHERE run_id=?1 AND node_id=?2 AND type IN (?4,?5) AND json_extract(payload_json,'$.previous_session_key')=?3)`,
		strings.TrimSpace(runID), strings.TrimSpace(nodeID), strings.TrimSpace(sessionKey), WorkflowEventNodeQueued, WorkflowEventNodeSessionBound).Scan(&count)
	return count > 0, err
}

// ListOpenRunflowNodes returns rows that can still produce a turn or need a
// decision: pending claims that have not started (含等待用户/等待核实的 parked 行)
// and running turns. Terminal rows are history and are never rewritten by
// cancellation.
func (s *TaskStore) ListOpenRunflowNodes(ctx context.Context, runID string) ([]RunflowNode, error) {
	return listOpenRunflowNodes(ctx, s.db, runID)
}

func listOpenRunflowNodes(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, runID string) ([]RunflowNode, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE run_id=? AND status IN (?,?) ORDER BY created_at,id`,
		runID, RunflowNodePending, RunflowNodeRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunflowNode{}
	for rows.Next() {
		n, err := scanRunflowNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, rows.Err()
}

// ListCancellableRunflowNodes 与 open 集合同构：cancel_run 关掉整个 Run，
// 停在审批/提问/核实上的 parked pending 行必须和未启动、运行中的行一起变
// cancelled。单节点取消仍由 CancelWorkflowNodeForRouter 按事实拒绝不该动的行。
func (s *TaskStore) ListCancellableRunflowNodes(ctx context.Context, runID string) ([]RunflowNode, error) {
	return s.ListOpenRunflowNodes(ctx, runID)
}

// pendingReason 只在目标状态为 pending 且这一轮停在「等待用户/等待核实」时非空；
// 其余转换一律清空诊断原因。它是解释字段，调度器不得据它分支。
func (s *TaskStore) transitionRunflowNode(ctx context.Context, n RunflowNode, from []string, to, pendingReason, eventType string, payload map[string]any, resetStart bool) (bool, error) {
	if len(from) == 0 {
		return false, errors.New("workflow node transition requires a source status")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	outputJSON, err := marshalWorkflowJSON(payload)
	if err != nil {
		return false, err
	}
	if to != RunflowNodePending {
		pendingReason = ""
	}
	// Requeue clears the start stamp because the next execution has not begun.
	// Cancel/定论 are terminal evidence: they must keep started_at so the
	// record still says when the turn began. Wiping it here made the only
	// trace of an in-flight turn disappear exactly when an operator cancelled.
	var res sql.Result
	if resetStart {
		guard, update := "", ""
		args := append([]any{to, pendingReason, outputJSON, stamp, n.ID, n.ExecutionGen, n.BindingVersion}, statusArgs(from)...)
		if eventType == WorkflowEventNodeRequeued && n.Status == RunflowNodePending {
			guard = unsentNodeGuard
		}
		if eventType == WorkflowEventNodeRequeued && payload["reason"] == "startup_started_without_session" {
			guard = " AND session_key=''"
		}
		// Only an unbound startup attempt can carry its instruction across
		// generations. A concurrent session bind must win over this requeue.
		if eventType == WorkflowEventNodeRequeued && unboundProjectCorrection(n, payload["reason"]) {
			update = `,input_json=json_set(input_json,'$.project_correction_gen',CAST(execution_gen+1 AS TEXT))`
			guard = ` AND session_key='' AND json_extract(input_json,'$.project_correction')=? AND json_extract(input_json,'$.project_correction_gen')=?`
			args = append(args, n.Input["project_correction"], fmt.Sprint(n.ExecutionGen))
		}
		res, err = tx.ExecContext(ctx,
			`UPDATE runflow_nodes SET status=?, pending_reason=?, execution_gen=execution_gen+1, started_at='', finished_at='', output_json=?, updated_at=?`+update+` WHERE id=? AND execution_gen=? AND binding_version=? AND status IN (`+sqlPlaceholders(len(from))+`)`+guard, args...)
	} else {
		guard := ""
		if legacyAutoRestored(n) && eventType == WorkflowEventNodeUnknown {
			guard = unsentNodeGuard + " AND session_key=? AND json_extract(output_json,'$.reason')=?"
		}
		args := append([]any{to, pendingReason, stamp, outputJSON, stamp, n.ID, n.ExecutionGen, n.BindingVersion}, statusArgs(from)...)
		if guard != "" {
			args = append(args, n.SessionKey, n.Output["reason"])
		} else if eventType == WorkflowEventNodeUnknown && payload["reason"] == lateRecoveryReason {
			guard = " AND session_key=? AND run_id=? AND node_id=? AND pending_reason='' AND " + liveRecoveryAllowed
			args = append(args, n.SessionKey, n.RunID, n.NodeID, n.RunID)
		}
		res, err = tx.ExecContext(ctx,
			`UPDATE runflow_nodes SET status=?, pending_reason=?, finished_at=?, output_json=?, updated_at=? WHERE id=? AND execution_gen=? AND binding_version=? AND status IN (`+sqlPlaceholders(len(from))+`)`+guard, args...)
	}
	if err != nil {
		return false, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if changed != 1 {
		return false, nil
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: n.RunID, Type: eventType, NodeID: n.NodeID, RunflowNodeID: n.ID,
		Payload: payload, CreatedAt: now,
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func sqlPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

var (
	cancellableRunflowNodeStatuses = []string{RunflowNodePending, RunflowNodeRunning}
	restorableRunflowNodeStatuses  = []string{RunflowNodeCancelled}
)

func statusArgs(statuses []string) []any {
	out := make([]any, len(statuses))
	for i, status := range statuses {
		out[i] = status
	}
	return out
}

// RequeueRunflowNode is only for evidence-backed restart (pending-not-sent
// or a running row with no bound session). It keeps the session
// binding and row identity; the original claim/start events stay in the
// ledger, so the retry is auditable. 重新排队清空诊断原因：这一行重新变成
// 「可执行」，等待解释不再成立。
func (s *TaskStore) RequeueRunflowNode(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	if n.Status != RunflowNodeRunning && !workflowNodeUnsent(n) {
		return false, nil
	}
	return s.transitionRunflowNode(ctx, n, []string{n.Status}, RunflowNodePending, "", WorkflowEventNodeRequeued,
		map[string]any{"reason": reason}, true)
}

func (s *TaskStore) CancelRunflowNode(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	return s.transitionRunflowNode(ctx, n, cancellableRunflowNodeStatuses, RunflowNodeCancelled, "", WorkflowEventNodeCancelled,
		map[string]any{"reason": reason}, false)
}

// MarkRunflowNodeRecoveryPending 把「执行事实无法确定」的行停在 pending +
// recovery_required 诊断上：不再自动重放（副作用不可证明），由恢复对账按会话
// 证据定论，或由 Router 显式 resume/定论。
func (s *TaskStore) MarkRunflowNodeRecoveryPending(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	if n.Status != RunflowNodeRunning && n.Status != RunflowNodePending {
		return false, nil
	}
	out := parkRunflowOutput(map[string]any{"reason": reason}, "recovery_required")
	if n.Status == RunflowNodeRunning && reason == "startup_ambiguous_side_effect" {
		out["startup_interrupted"] = true
	}
	return s.transitionRunflowNode(ctx, n, []string{n.Status}, RunflowNodePending, RunflowNodePendingReasonRecoveryRequired, WorkflowEventNodeUnknown, out, false)
}

// RestoreRunflowNode is for operator/Router correction: a node that the
// startup reconciliation (or an operator) marked as cancelled or recovery-pending
// but whose worker is actually still running or can be retried. Allows
// cancelled → pending and recovery-pending → pending (clears the diagnostic
// reason and the park marker so the row becomes schedulable again); does not
// touch awaiting rows or success/fail/skipped.
func (s *TaskStore) RestoreRunflowNode(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	from := restorableRunflowNodeStatuses
	if n.Status == RunflowNodePending && n.PendingReason == RunflowNodePendingReasonRecoveryRequired {
		from = []string{RunflowNodePending}
	}
	return s.transitionRunflowNode(ctx, n, from, RunflowNodePending, "", WorkflowEventNodeRestored,
		map[string]any{"reason": reason}, true)
}

// ConfirmRunflowNodeVerified 记下「Router 读过会话，这条结论算数」。
//
// 状态不动（节点一直是 success/skipped），只清掉 output 里的 unverified 标记并
// 留下凭什么。它保住产出、只改证据资格 —— 节点的真实结论来自真实执行，不再有
// 「不带动作事实直接把节点定成结论」的写入（计划 24 章）。
//
// 只从 success/skipped 且带 unverified 的行出发。判重靠读到的行：核对过的行
// 已经没有 unverified，再调直接返回 false，不重复记账。
func (s *TaskStore) ConfirmRunflowNodeVerified(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	unverified, _ := n.Output["unverified"].(bool)
	if !unverified {
		return false, nil
	}
	output := cloneWorkflowOutput(n.Output)
	if output == nil {
		output = map[string]any{}
	}
	delete(output, "unverified")
	now := time.Now().UTC()
	output["verified_by"] = reason
	output["verified_at"] = now.Format(time.RFC3339Nano)
	outputJSON, err := marshalWorkflowJSON(output)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE runflow_nodes SET output_json=?, updated_at=? WHERE id=? AND status IN (?,?)`,
		outputJSON, now.Format(time.RFC3339Nano), n.ID, RunflowNodeSuccess, RunflowNodeSkipped)
	if err != nil {
		return false, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if changed != 1 {
		return false, nil
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: n.RunID, Type: WorkflowEventNodeVerified, NodeID: n.NodeID, RunflowNodeID: n.ID,
		Payload: map[string]any{"reason": reason, "status": n.Status}, CreatedAt: now,
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ErrRunflowNodeNotActionable is a typed refusal for operator verbs. It
// keeps HTTP callers from translating a program bug into a 500.
var ErrRunflowNodeNotActionable = errors.New("workflow node run is not in a state this action accepts")

// CreateRetryRunflowNode requeues the original row in place (same unique
// node row, execution_gen bumped). The original output and any comment bound
// to it are never rewritten; the retry is recorded as ledger events, not a
// rewrite of history.
//
// created=false 表示该行已被并发调用重排到不可重入的状态；调用方必须跳过
// node_retried 记账、投影重置与唤醒，否则同一重试会被记两遍、跑两遍。
func (s *TaskStore) CreateRetryRunflowNode(ctx context.Context, run *Runflow, original RunflowNode) (RunflowNode, bool, error) {
	return s.CreateRetryRunflowNodeWithSession(ctx, run, original, "")
}

// CreateRetryRunflowNodeWithSession requeues the row in place and optionally
// carries a deliberately selected session into it. Empty keeps the old
// fresh-session behavior.
func (s *TaskStore) CreateRetryRunflowNodeWithSession(ctx context.Context, run *Runflow, original RunflowNode, sessionKey string) (RunflowNode, bool, error) {
	mode := RouterSessionModeNew
	if strings.TrimSpace(sessionKey) != "" {
		mode = RouterSessionModeContinue
	}
	return s.createRetryRunflowNodeWithSessionMode(ctx, run, original, mode, sessionKey)
}

func (s *TaskStore) createRetryRunflowNodeWithSessionMode(ctx context.Context, run *Runflow, original RunflowNode, sessionMode, sessionKey string) (RunflowNode, bool, error) {
	if original.ID == "" || run == nil || original.RunID != run.ID {
		return RunflowNode{}, false, fmt.Errorf("workflow node run %q does not belong to run", original.ID)
	}
	next := resumedNode(run, original)
	if original.Status == RunflowNodeFail || (original.Status == RunflowNodePending && original.PendingReason == RunflowNodePendingReasonRecoveryRequired) {
		if kind, _ := classifySupervisionFailure(original); kind != SupervisionFailureQuota {
			used, _ := toInt(next.Input["supervision_retries"])
			next.Input["supervision_retries"] = used + 1
		}
	}
	if sessionMode == RouterSessionModeContinue {
		next.SessionKey = strings.TrimSpace(sessionKey)
		next.Input[workflowNodeSessionModeKey] = RouterSessionModeContinue
	} else {
		next.Input[workflowNodeSessionModeKey] = RouterSessionModeNew
	}
	next.BindingVersion = original.BindingVersion
	if next.SessionKey != original.SessionKey || sessionMode == RouterSessionModeNew {
		next.BindingVersion++
	}
	requeued, changed, err := s.requeueNode(ctx, run, original, next, "")
	if err != nil {
		return RunflowNode{}, false, err
	}
	if changed && ctx.Value(projectCorrectionFactKey{}) == nil {
		if _, aerr := NewPendingAskStore(s.db).EndOpenWorkflowQuestionAsksForRunflowNode(ctx, original.ID, "workflow node left awaiting answer"); aerr != nil {
			return RunflowNode{}, false, aerr
		}
	}
	return requeued, changed, nil
}

func resumedNode(run *Runflow, original RunflowNode) RunflowNode {
	next := original
	next.Model = runflowNodeModelForAttempt(run, original)
	next.Input = cloneWorkflowOutput(original.Input)
	if next.Input == nil {
		next.Input = map[string]any{}
	}
	next.Status = RunflowNodePending
	next.PendingReason = ""
	next.SessionKey = ""
	next.Output = nil
	return next
}

func (s *TaskStore) CreateAnsweredRunflowNode(ctx context.Context, run *Runflow, original RunflowNode, answer, activityID string) (RunflowNode, bool, error) {
	return s.createAnsweredRunflowNodeWithSessionMode(ctx, run, original, answer, activityID, RouterSessionModeContinue, original.SessionKey)
}

func (s *TaskStore) CreateAnsweredRunflowNodeWithSession(ctx context.Context, run *Runflow, original RunflowNode, answer, activityID, sessionKey string) (RunflowNode, bool, error) {
	return s.createAnsweredRunflowNodeWithSessionMode(ctx, run, original, answer, activityID, RouterSessionModeContinue, sessionKey)
}

func (s *TaskStore) createAnsweredRunflowNodeWithSessionMode(ctx context.Context, run *Runflow, original RunflowNode, answer, activityID, sessionMode, sessionKey string) (RunflowNode, bool, error) {
	if original.ID == "" || run == nil || original.RunID != run.ID {
		return RunflowNode{}, false, fmt.Errorf("workflow node run %q does not belong to run", original.ID)
	}
	// 可回答的行 = 停在「等待回答」诊断上的 pending 行；新 claim、等待核实或
	// 等待审批的行没有待回答的问题，不能从答案入口动。
	if original.Status != RunflowNodePending || original.PendingReason != RunflowNodePendingReasonAwaitingAnswer {
		return RunflowNode{}, false, ErrWorkflowNodeAnswerNotActionable
	}
	next := resumedNode(run, original)
	next.Input["user_answer"] = strings.TrimSpace(answer)
	next.Input["user_answer_activity_id"] = strings.TrimSpace(activityID)
	next.Input["answered_question"] = runflowNodeText(original, "question", "reason", "summary", "error")
	delete(next.Input, "prev_attempt_progress")
	if sessionMode == RouterSessionModeContinue {
		next.SessionKey = strings.TrimSpace(sessionKey)
		next.Input[workflowNodeSessionModeKey] = RouterSessionModeContinue
	} else {
		next.Input[workflowNodeSessionModeKey] = RouterSessionModeNew
	}
	next.BindingVersion = original.BindingVersion
	if next.SessionKey != original.SessionKey || sessionMode == RouterSessionModeNew {
		next.BindingVersion++
	}
	return s.requeueNode(ctx, run, original, next, strings.TrimSpace(activityID))
}

func cloneWorkflowOutput(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func unboundProjectCorrection(n RunflowNode, reason any) bool {
	instruction, _ := n.Input["project_correction"].(string)
	return reason == "startup_started_without_session" && n.Status == RunflowNodeRunning && n.SessionKey == "" && instruction != "" && n.Input["project_correction_gen"] == fmt.Sprint(n.ExecutionGen)
}
