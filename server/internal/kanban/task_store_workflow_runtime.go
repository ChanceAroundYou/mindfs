package kanban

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
		`SELECT `+runflowNodeColumns+` FROM workflow_node_runs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return RunflowNode{}, ErrRunflowNodeNotFound
	}
	if err != nil {
		return RunflowNode{}, err
	}
	return *node, nil
}

func (s *TaskStore) WorkflowNodeHasSession(ctx context.Context, runID, nodeID, sessionKey string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM workflow_node_runs WHERE run_id=?1 AND node_id=?2 AND session_key=?3
 UNION ALL SELECT 1 FROM workflow_run_events WHERE run_id=?1 AND node_id=?2 AND type IN (?4,?5) AND json_extract(payload_json,'$.previous_session_key')=?3)`,
		strings.TrimSpace(runID), strings.TrimSpace(nodeID), strings.TrimSpace(sessionKey), WorkflowEventNodeQueued, WorkflowEventNodeSessionBound).Scan(&count)
	return count > 0, err
}

// ListOpenRunflowNodes returns rows that can still produce a turn or need a
// decision: queued claims that have not started and running turns. Terminal
// rows are history and are never rewritten by cancellation.
func (s *TaskStore) ListOpenRunflowNodes(ctx context.Context, runID string) ([]RunflowNode, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runflowNodeColumns+` FROM workflow_node_runs WHERE run_id=? AND status IN (?,?) ORDER BY created_at,id`,
		runID, RunflowNodeQueued, RunflowNodeRunning)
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

// ListCancellableRunflowNodes includes waiting_user rows. cancel_run closes
// the whole run, so a node parked on an approval/question must become cancelled
// together with queued/running rows. Single-node cancel still refuses
// waiting_user in CancelWorkflowNodeForRouter; only run-level cancellation
// widens the set.
func (s *TaskStore) ListCancellableRunflowNodes(ctx context.Context, runID string) ([]RunflowNode, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runflowNodeColumns+` FROM workflow_node_runs WHERE run_id=? AND status IN (?,?,?) ORDER BY created_at,id`,
		runID, RunflowNodeQueued, RunflowNodeRunning, RunflowNodeWaitingUser)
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

func (s *TaskStore) transitionRunflowNode(ctx context.Context, n RunflowNode, from []string, to, eventType string, payload map[string]any, resetStart bool) (bool, error) {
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
	// Requeue clears the start stamp because the next attempt has not begun.
	// Cancel/unknown are terminal evidence: they must keep started_at so the
	// record still says when the turn began. Wiping it here made the only
	// trace of an in-flight turn disappear exactly when an operator cancelled.
	var res sql.Result
	if resetStart {
		res, err = tx.ExecContext(ctx,
			`UPDATE workflow_node_runs SET status=?, execution_gen=execution_gen+1, started_at='', finished_at='', output_json=?, updated_at=? WHERE id=? AND execution_gen=? AND binding_version=? AND status IN (`+sqlPlaceholders(len(from))+`)`,
			append([]any{to, outputJSON, stamp, n.ID, n.ExecutionGen, n.BindingVersion}, statusArgs(from)...)...)
	} else {
		res, err = tx.ExecContext(ctx,
			`UPDATE workflow_node_runs SET status=?, finished_at=?, output_json=?, updated_at=? WHERE id=? AND execution_gen=? AND binding_version=? AND status IN (`+sqlPlaceholders(len(from))+`)`,
			append([]any{to, stamp, outputJSON, stamp, n.ID, n.ExecutionGen, n.BindingVersion}, statusArgs(from)...)...)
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
		Attempt: n.Attempt, Payload: payload, CreatedAt: now,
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
	activeRunflowNodeStatuses      = []string{RunflowNodeQueued, RunflowNodeRunning}
	cancellableRunflowNodeStatuses = []string{RunflowNodeQueued, RunflowNodeRunning, RunflowNodeWaitingUser}
	restorableRunflowNodeStatuses  = []string{RunflowNodeCancelled, RunflowNodeUnknown}
	// resolvableRunflowNodeStatuses 是「临时/异常状态，Router 有权定论」的集合。
	// fail 也在里面：失败可能是误判（环境抖动、依赖没装），Router 读过会话后
	// 可以判它是真失败还是该重排。
	resolvableRunflowNodeStatuses = []string{RunflowNodeCancelled, RunflowNodeUnknown, RunflowNodeFail}
)

func statusArgs(statuses []string) []any {
	out := make([]any, len(statuses))
	for i, status := range statuses {
		out[i] = status
	}
	return out
}

// RequeueRunflowNode is only for evidence-backed restart (queued-not-sent
// or a running row whose session is known resumable). It keeps the session
// binding and attempt identity; the original claim/start events stay in the
// ledger, so the retry is auditable.
func (s *TaskStore) RequeueRunflowNode(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	return s.transitionRunflowNode(ctx, n, activeRunflowNodeStatuses, RunflowNodeQueued, WorkflowEventNodeRequeued,
		map[string]any{"reason": reason}, true)
}

func (s *TaskStore) CancelRunflowNode(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	return s.transitionRunflowNode(ctx, n, cancellableRunflowNodeStatuses, RunflowNodeCancelled, WorkflowEventNodeCancelled,
		map[string]any{"reason": reason}, false)
}

func (s *TaskStore) MarkRunflowNodeUnknown(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	return s.transitionRunflowNode(ctx, n, activeRunflowNodeStatuses, RunflowNodeUnknown, WorkflowEventNodeUnknown,
		map[string]any{"reason": reason}, false)
}

// RestoreRunflowNode is for operator/Router correction: a node that the
// startup reconciliation (or an operator) marked as cancelled/unknown but whose
// worker is actually still running or can be retried. Only allows
// cancelled/unknown → queued; does not touch success/fail/skipped.
func (s *TaskStore) RestoreRunflowNode(ctx context.Context, n RunflowNode, reason string) (bool, error) {
	return s.transitionRunflowNode(ctx, n, restorableRunflowNodeStatuses, RunflowNodeQueued, WorkflowEventNodeRestored,
		map[string]any{"reason": reason}, true)
}

// SetRunflowNodeStatus 消除一个临时状态：把 cancelled/unknown/fail 的节点定到
// 真实结论。unknown 不该是终点 —— 它只是「调度器不知道发生了什么」，Router 读过
// 会话之后必须把它变成 running 能继续、或 success/fail 的定论。
//
// 只从 resolvableRunflowNodeStatuses 出发：success/skipped 是已结算的结论，改它等于
// 篡改历史；queued/running/waiting_user 是活的，改它该走 requeue/cancel/answer。
// 目标只收 queued/success/fail/skipped —— running 不是能被「设定」的状态，它由
// driver 在真的拉起 attempt 时写。
func (s *TaskStore) SetRunflowNodeStatus(ctx context.Context, n RunflowNode, target, reason string) (bool, error) {
	payload := map[string]any{"reason": reason, "from": n.Status, "to": target}
	// queued 意味着下一轮 attempt 还没开始，起始戳必须清掉；定成结论则留着
	// started_at/finished_at，那是「这一轮什么时候跑的」的唯一痕迹。
	resetStart := target == RunflowNodeQueued
	return s.transitionRunflowNode(ctx, n, resolvableRunflowNodeStatuses, target, WorkflowEventNodeStatusSet, payload, resetStart)
}

// ConfirmRunflowNodeVerified 记下「Router 读过会话，这条结论算数」。
//
// 状态不动（节点一直是 success/skipped），只清掉 output 里的 unverified 标记并
// 留下凭什么。这与 SetRunflowNodeStatus 是两件事：后者改状态并**重写** output
// （payload 就是新的 output_json），用在 unverified 行上会把节点的真实产出冲掉，
// 而这里要保住产出、只改证据资格。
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
		`UPDATE workflow_node_runs SET output_json=?, updated_at=? WHERE id=? AND status IN (?,?)`,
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
		Attempt: n.Attempt, Payload: map[string]any{"reason": reason, "status": n.Status}, CreatedAt: now,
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

// CreateRetryRunflowNode inserts attempt+1 linked to the original row. The
// original row, its output, and any comment bound to it are never touched; the
// retry is a new attempt identity, not a rewrite of history.
//
// created=false 表示 (node, attempt+1) 已被并发调用建好；调用方必须跳过
// node_retried 记账、投影重置与唤醒，否则同一重试会被记两遍、跑两遍。
func (s *TaskStore) CreateRetryRunflowNode(ctx context.Context, run *Runflow, original RunflowNode) (RunflowNode, bool, error) {
	return s.CreateRetryRunflowNodeWithSession(ctx, run, original, "")
}

// CreateRetryRunflowNodeWithSession creates attempt+1 and optionally carries
// a deliberately selected session into it. Empty keeps the old fresh-session behavior.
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
	if original.Status == RunflowNodeFail || original.Status == RunflowNodeUnknown {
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
	return s.requeueNode(ctx, run, original, next, "")
}

func resumedNode(run *Runflow, original RunflowNode) RunflowNode {
	next := original
	next.Model = runflowNodeModelForAttempt(run, original)
	next.Input = cloneWorkflowOutput(original.Input)
	if next.Input == nil {
		next.Input = map[string]any{}
	}
	next.Status = RunflowNodeQueued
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
	if original.Status != RunflowNodeWaitingUser {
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
