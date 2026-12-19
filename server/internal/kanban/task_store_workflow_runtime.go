package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Runtime transitions are deliberately separate from FinishWorkflowNodeRun:
// cancellation must be able to stop a row that never started (queued), and
// restart recovery must put a started-but-not-delivered row back into queued
// without inventing a terminal outcome. Every transition is one transaction
// with its typed ledger event.

func (s *TaskStore) WorkflowNodeRunByID(ctx context.Context, id string) (NodeRun, error) {
	node, err := scanWorkflowNodeRun(s.db.QueryRowContext(ctx,
		`SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return NodeRun{}, ErrWorkflowNodeRunNotFound
	}
	if err != nil {
		return NodeRun{}, err
	}
	return *node, nil
}

func (s *TaskStore) WorkflowNodeHasSession(ctx context.Context, runID, nodeID, sessionKey string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workflow_node_runs WHERE run_id=? AND node_id=? AND session_key=?`,
		strings.TrimSpace(runID), strings.TrimSpace(nodeID), strings.TrimSpace(sessionKey)).Scan(&count)
	return count > 0, err
}

// ListOpenWorkflowNodeRuns returns rows that can still produce a turn or need a
// decision: queued claims that have not started and running turns. Terminal
// rows are history and are never rewritten by cancellation.
func (s *TaskStore) ListOpenWorkflowNodeRuns(ctx context.Context, runID string) ([]NodeRun, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE run_id=? AND status IN (?,?) ORDER BY created_at,id`,
		runID, NodeRunQueued, NodeRunRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NodeRun{}
	for rows.Next() {
		n, err := scanWorkflowNodeRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, rows.Err()
}

// ListCancellableWorkflowNodeRuns includes waiting_user rows. cancel_run closes
// the whole run, so a node parked on an approval/question must become cancelled
// together with queued/running rows. Single-node cancel still refuses
// waiting_user in CancelWorkflowNodeForRouter; only run-level cancellation
// widens the set.
func (s *TaskStore) ListCancellableWorkflowNodeRuns(ctx context.Context, runID string) ([]NodeRun, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE run_id=? AND status IN (?,?,?) ORDER BY created_at,id`,
		runID, NodeRunQueued, NodeRunRunning, NodeRunWaitingUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NodeRun{}
	for rows.Next() {
		n, err := scanWorkflowNodeRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, rows.Err()
}

func (s *TaskStore) transitionWorkflowNodeRun(ctx context.Context, n NodeRun, from []string, to, eventType string, payload map[string]any, resetStart bool) (bool, error) {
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
	if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: n.RunID, Type: eventType, NodeID: n.NodeID, NodeRunID: n.ID,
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
	activeNodeRunStatuses      = []string{NodeRunQueued, NodeRunRunning}
	cancellableNodeRunStatuses = []string{NodeRunQueued, NodeRunRunning, NodeRunWaitingUser}
	restorableNodeRunStatuses  = []string{NodeRunCancelled, NodeRunUnknown}
	// resolvableNodeRunStatuses 是「临时/异常状态，Router 有权定论」的集合。
	// fail 也在里面：失败可能是误判（环境抖动、依赖没装），Router 读过会话后
	// 可以判它是真失败还是该重排。
	resolvableNodeRunStatuses = []string{NodeRunCancelled, NodeRunUnknown, NodeRunFail}
)

func statusArgs(statuses []string) []any {
	out := make([]any, len(statuses))
	for i, status := range statuses {
		out[i] = status
	}
	return out
}

// RequeueWorkflowNodeRun is only for evidence-backed restart (queued-not-sent
// or a running row whose session is known resumable). It keeps the session
// binding and attempt identity; the original claim/start events stay in the
// ledger, so the retry is auditable.
func (s *TaskStore) RequeueWorkflowNodeRun(ctx context.Context, n NodeRun, reason string) (bool, error) {
	return s.transitionWorkflowNodeRun(ctx, n, activeNodeRunStatuses, NodeRunQueued, WorkflowEventNodeRequeued,
		map[string]any{"reason": reason}, true)
}

func (s *TaskStore) CancelWorkflowNodeRun(ctx context.Context, n NodeRun, reason string) (bool, error) {
	return s.transitionWorkflowNodeRun(ctx, n, cancellableNodeRunStatuses, NodeRunCancelled, WorkflowEventNodeCancelled,
		map[string]any{"reason": reason}, false)
}

func (s *TaskStore) MarkWorkflowNodeRunUnknown(ctx context.Context, n NodeRun, reason string) (bool, error) {
	return s.transitionWorkflowNodeRun(ctx, n, activeNodeRunStatuses, NodeRunUnknown, WorkflowEventNodeUnknown,
		map[string]any{"reason": reason}, false)
}

// RestoreWorkflowNodeRun is for operator/Router correction: a node that the
// startup reconciliation (or an operator) marked as cancelled/unknown but whose
// worker is actually still running or can be retried. Only allows
// cancelled/unknown → queued; does not touch success/fail/skipped.
func (s *TaskStore) RestoreWorkflowNodeRun(ctx context.Context, n NodeRun, reason string) (bool, error) {
	return s.transitionWorkflowNodeRun(ctx, n, restorableNodeRunStatuses, NodeRunQueued, WorkflowEventNodeRestored,
		map[string]any{"reason": reason}, true)
}

// SetWorkflowNodeRunStatus 消除一个临时状态：把 cancelled/unknown/fail 的节点定到
// 真实结论。unknown 不该是终点 —— 它只是「调度器不知道发生了什么」，Router 读过
// 会话之后必须把它变成 running 能继续、或 success/fail 的定论。
//
// 只从 resolvableNodeRunStatuses 出发：success/skipped 是已结算的结论，改它等于
// 篡改历史；queued/running/waiting_user 是活的，改它该走 requeue/cancel/answer。
// 目标只收 queued/success/fail/skipped —— running 不是能被「设定」的状态，它由
// driver 在真的拉起 attempt 时写。
func (s *TaskStore) SetWorkflowNodeRunStatus(ctx context.Context, n NodeRun, target, reason string) (bool, error) {
	payload := map[string]any{"reason": reason, "from": n.Status, "to": target}
	// queued 意味着下一轮 attempt 还没开始，起始戳必须清掉；定成结论则留着
	// started_at/finished_at，那是「这一轮什么时候跑的」的唯一痕迹。
	resetStart := target == NodeRunQueued
	return s.transitionWorkflowNodeRun(ctx, n, resolvableNodeRunStatuses, target, WorkflowEventNodeStatusSet, payload, resetStart)
}

// ConfirmWorkflowNodeRunVerified 记下「Router 读过会话，这条结论算数」。
//
// 状态不动（节点一直是 success/skipped），只清掉 output 里的 unverified 标记并
// 留下凭什么。这与 SetWorkflowNodeRunStatus 是两件事：后者改状态并**重写** output
// （payload 就是新的 output_json），用在 unverified 行上会把节点的真实产出冲掉，
// 而这里要保住产出、只改证据资格。
//
// 只从 success/skipped 且带 unverified 的行出发。判重靠读到的行：核对过的行
// 已经没有 unverified，再调直接返回 false，不重复记账。
func (s *TaskStore) ConfirmWorkflowNodeRunVerified(ctx context.Context, n NodeRun, reason string) (bool, error) {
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
		outputJSON, now.Format(time.RFC3339Nano), n.ID, NodeRunSuccess, NodeRunSkipped)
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
	if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: n.RunID, Type: WorkflowEventNodeVerified, NodeID: n.NodeID, NodeRunID: n.ID,
		Attempt: n.Attempt, Payload: map[string]any{"reason": reason, "status": n.Status}, CreatedAt: now,
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ErrWorkflowNodeRunNotActionable is a typed refusal for operator verbs. It
// keeps HTTP callers from translating a program bug into a 500.
var ErrWorkflowNodeRunNotActionable = errors.New("workflow node run is not in a state this action accepts")

// CreateRetryWorkflowNodeRun inserts attempt+1 linked to the original row. The
// original row, its output, and any comment bound to it are never touched; the
// retry is a new attempt identity, not a rewrite of history.
//
// created=false 表示 (node, attempt+1) 已被并发调用建好；调用方必须跳过
// node_retried 记账、投影重置与唤醒，否则同一重试会被记两遍、跑两遍。
func (s *TaskStore) CreateRetryWorkflowNodeRun(ctx context.Context, run *WorkflowRun, original NodeRun) (NodeRun, bool, error) {
	return s.CreateRetryWorkflowNodeRunWithSession(ctx, run, original, "")
}

// CreateRetryWorkflowNodeRunWithSession creates attempt+1 and optionally carries
// a deliberately selected session into it. Empty keeps the old fresh-session behavior.
func (s *TaskStore) CreateRetryWorkflowNodeRunWithSession(ctx context.Context, run *WorkflowRun, original NodeRun, sessionKey string) (NodeRun, bool, error) {
	mode := RouterSessionModeNew
	if strings.TrimSpace(sessionKey) != "" {
		mode = RouterSessionModeContinue
	}
	return s.createRetryWorkflowNodeRunWithSessionMode(ctx, run, original, mode, sessionKey)
}

func (s *TaskStore) createRetryWorkflowNodeRunWithSessionMode(ctx context.Context, run *WorkflowRun, original NodeRun, sessionMode, sessionKey string) (NodeRun, bool, error) {
	if original.ID == "" || run == nil || original.RunID != run.ID {
		return NodeRun{}, false, fmt.Errorf("workflow node run %q does not belong to run", original.ID)
	}
	next := NodeRun{
		ID:              workflowNodeRunID(run.ID, original.NodeID, original.LoopPath, original.Iteration, original.Attempt+1),
		RunID:           run.ID,
		NodeID:          original.NodeID,
		LoopPath:        original.LoopPath,
		Iteration:       original.Iteration,
		Attempt:         original.Attempt + 1,
		Agent:           original.Agent,
		Model:           workflowRunNodeModelForAttempt(run, original),
		CapabilityBasis: original.CapabilityBasis,
		SessionKey:      "",
		Input:           cloneWorkflowOutput(original.Input),
		Status:          NodeRunQueued,
		PrevAttemptID:   original.ID,
	}
	if next.Input == nil {
		next.Input = map[string]any{}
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
	if original.Status == NodeRunSuccess {
		return s.reopenSuccessfulNode(ctx, original, next)
	}
	return s.claimWorkflowNodeRun(ctx, next, &original)
}

// CreateAnsweredWorkflowNodeRun 是「带着用户答复重跑」的尝试行：在重试行基础上
// 显式续用原会话，并把答复写进 Input。
//
// 答复不能只放在一条 comment/outbox 行里：那个通道只在节点回合**结束**时被消费，
// 而停住的节点没有在跑的回合。写进 NodeRun.Input 才能保证下一次 prepare 一定能
// 看到它（并且随行持久化，进程重启也不丢）。
//
// created=false 表示该 (node, attempt+1) 已被并发调用建好；此时返回的是既有行，
// 调用方必须自己核对是不是自己的答复，不能假装成功。
func (s *TaskStore) CreateAnsweredWorkflowNodeRun(ctx context.Context, run *WorkflowRun, original NodeRun, answer, activityID string) (NodeRun, bool, error) {
	return s.createAnsweredWorkflowNodeRunWithSessionMode(ctx, run, original, answer, activityID, RouterSessionModeContinue, original.SessionKey)
}

func (s *TaskStore) CreateAnsweredWorkflowNodeRunWithSession(ctx context.Context, run *WorkflowRun, original NodeRun, answer, activityID, sessionKey string) (NodeRun, bool, error) {
	return s.createAnsweredWorkflowNodeRunWithSessionMode(ctx, run, original, answer, activityID, RouterSessionModeContinue, sessionKey)
}

func (s *TaskStore) createAnsweredWorkflowNodeRunWithSessionMode(ctx context.Context, run *WorkflowRun, original NodeRun, answer, activityID, sessionMode, sessionKey string) (NodeRun, bool, error) {
	if original.ID == "" || run == nil || original.RunID != run.ID {
		return NodeRun{}, false, fmt.Errorf("workflow node run %q does not belong to run", original.ID)
	}
	input := cloneWorkflowOutput(original.Input)
	if input == nil {
		input = map[string]any{}
	}
	input["user_answer"] = strings.TrimSpace(answer)
	if activityID = strings.TrimSpace(activityID); activityID != "" {
		input["user_answer_activity_id"] = activityID
	}
	next := NodeRun{
		ID:              workflowNodeRunID(run.ID, original.NodeID, original.LoopPath, original.Iteration, original.Attempt+1),
		RunID:           run.ID,
		NodeID:          original.NodeID,
		LoopPath:        original.LoopPath,
		Iteration:       original.Iteration,
		Attempt:         original.Attempt + 1,
		Agent:           original.Agent,
		Model:           workflowRunNodeModelForAttempt(run, original),
		CapabilityBasis: original.CapabilityBasis,
		SessionKey:      "",
		Input:           input,
		Status:          NodeRunQueued,
		PrevAttemptID:   original.ID,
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
	return s.claimWorkflowNodeRun(ctx, next, &original)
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
