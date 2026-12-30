package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// A worker may return blocked without asking a question. It has finished
// this attempt, but only an explicit project instruction may continue it.
// Do not change the retry rules for automatic supervision.
func projectDependencyBlocked(row RunflowNode) bool {
	reason, _ := row.Output["reason"].(string)
	return row.Status == RunflowNodePending && row.PendingReason == "" && row.NotBefore == "" &&
		!row.FinishedAt.IsZero() && strings.TrimSpace(row.SessionKey) != "" &&
		row.Output["outcome"] == "blocked" && strings.TrimSpace(reason) != "" &&
		row.Output["question"] == nil && row.Output["unverified"] == nil && row.Output[WorkflowParkOutputKey] == nil
}

// projectRepairIndependent reports whether neither node depends on the other.
func projectRepairIndependent(graph WorkflowDefinition, a, b string) bool {
	return a != b && !workflowDescendants([]string{a}, graph)[b] && !workflowDescendants([]string{b}, graph)[a]
}

// Apply exactly the same occupancy rules before and under the writer lock.
func projectRepairOpenAllowed(run *Runflow, target RunflowNode, open []RunflowNode, running func(string) bool) bool {
	seen := map[string]bool{target.NodeID: true}
	for _, other := range open {
		if other.ID == target.ID {
			continue
		}
		node, ok := workflowNodeByID(run.Graph, other.NodeID)
		if seen[other.NodeID] {
			return false
		}
		seen[other.NodeID] = true
		if !projectDependencyBlocked(target) || other.RunID != run.ID || other.LoopPath != "" || !ok || node.Kind != NodeKindAgent || !projectDependencyBlocked(other) || !projectRepairIndependent(run.Graph, target.NodeID, other.NodeID) || (running != nil && running(other.SessionKey)) {
			return false
		}
	}
	return true
}

func guardOtherRunningRuns(ctx context.Context, q queryRower, run *Runflow) error {
	var active bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflows r JOIN runflow_nodes n ON n.run_id=r.id WHERE r.task_id=? AND r.id<>? AND n.status='running')`, run.TaskID, run.ID).Scan(&active); err != nil {
		return err
	}
	if active {
		return fmt.Errorf("%w: another Run has an active worker", ErrRunflowNodeNotActionable)
	}
	return nil
}

// Check the original task and execution row without scheduling any work.
func (s *Service) preflightProjectRepair(ctx context.Context, rootID, taskID, runID, runflowNodeID, instruction string) (RunflowNode, error) {
	instruction = strings.TrimSpace(instruction)
	if instruction == "" || strings.TrimSpace(runID) == "" || strings.TrimSpace(runflowNodeID) == "" {
		return RunflowNode{}, fmt.Errorf("%w: run, node run and instruction required", ErrRunflowNodeNotActionable)
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	if task.Status != StatusPending {
		return RunflowNode{}, fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	run, found, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	if !found || run.ID != strings.TrimSpace(runID) {
		return RunflowNode{}, fmt.Errorf("%w: current run changed", ErrRunflowNodeNotActionable)
	}
	if err := guardOtherRunningRuns(ctx, store.db, run); err != nil {
		return RunflowNode{}, err
	}
	row, err := store.RunflowNodeByID(ctx, strings.TrimSpace(runflowNodeID))
	if err != nil {
		return RunflowNode{}, err
	}
	node, ok := workflowNodeByID(run.Graph, row.NodeID)
	blocked := projectDependencyBlocked(row)
	if row.RunID != run.ID || row.LoopPath != "" || !ok || node.Kind != NodeKindAgent || (row.Status != RunflowNodeSuccess && row.Status != RunflowNodeFail && row.Status != RunflowNodeCancelled && !blocked) {
		return RunflowNode{}, fmt.Errorf("%w: node is not a settled top-level agent", ErrRunflowNodeNotActionable)
	}
	open, err := store.ListOpenRunflowNodes(ctx, run.ID)
	if err != nil {
		return RunflowNode{}, err
	}
	if !projectRepairOpenAllowed(run, row, open, s.sessionRunning) {
		return RunflowNode{}, fmt.Errorf("%w: run has active or waiting nodes", ErrRunflowNodeNotActionable)
	}
	asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{TaskID: taskID, Kind: PendingAskKindQuestion})
	if err != nil {
		return RunflowNode{}, err
	}
	if len(asks) != 0 {
		return RunflowNode{}, fmt.Errorf("%w: task has an unanswered question", ErrRunflowNodeNotActionable)
	}
	if row.SessionKey != "" && s.sessionRunning(row.SessionKey) {
		return RunflowNode{}, fmt.Errorf("%w: session is active", ErrRunflowNodeNotActionable)
	}
	if key := strings.TrimSpace(row.SessionKey); key != "" {
		belongs, err := store.WorkflowNodeHasSession(ctx, run.ID, row.NodeID, key)
		if err != nil {
			return RunflowNode{}, err
		}
		if !belongs {
			return RunflowNode{}, fmt.Errorf("%w: session does not belong to node", ErrRunflowNodeNotActionable)
		}
	}
	return row, nil
}

// Persist the repair instruction with the new execution generation before
// waking the workflow. The caller owns authorization and effect deduplication.
func (s *Service) requestProjectRepair(ctx context.Context, rootID, taskID, runID, runflowNodeID, instruction string) (RunflowNode, error) {
	row, err := s.preflightProjectRepair(ctx, rootID, taskID, runID, runflowNodeID, instruction)
	if err != nil {
		return RunflowNode{}, err
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	run, err := store.RunflowByID(ctx, strings.TrimSpace(runID))
	if err != nil {
		return RunflowNode{}, err
	}
	instruction = strings.TrimSpace(instruction)
	mode, err := projectDefaultNodeSessionMode(ctx, store, run, row)
	if err != nil {
		return RunflowNode{}, err
	}
	key := ""
	if mode == RouterSessionModeContinue {
		key = strings.TrimSpace(row.SessionKey)
		belongs, err := store.WorkflowNodeHasSession(ctx, run.ID, row.NodeID, key)
		if err != nil {
			return RunflowNode{}, err
		}
		if !belongs {
			return RunflowNode{}, fmt.Errorf("%w: session does not belong to node", ErrRunflowNodeNotActionable)
		}
	}
	row.Input = cloneWorkflowOutput(row.Input)
	if row.Input == nil {
		row.Input = map[string]any{}
	}
	delete(row.Input, "answered_question")
	delete(row.Input, "prev_attempt_progress")
	if progress := s.prevAttemptProgress(ctx, rootID, row); progress != "" {
		row.Input["prev_attempt_progress"] = progress
	}
	// This is a project instruction, not a user answer or a Router decision.
	// The existing prompt renderer uses this marker to avoid attributing it to a user.
	row.Input["user_answer"] = instruction
	row.Input["user_answer_activity_id"] = routerNodeAnswerPrefix + "project-repair"
	row.NotBefore = ""
	repairGate := &projectRepairGateState{}
	repairCtx := context.WithValue(context.WithValue(ctx, projectRepairGuardKey{}, true), projectRepairGateStateKey{}, repairGate)
	next := resumedNode(run, row)
	if row.Status == RunflowNodeFail {
		if kind, _ := classifySupervisionFailure(row); kind != SupervisionFailureQuota {
			used, _ := toInt(next.Input["supervision_retries"])
			next.Input["supervision_retries"] = used + 1
		}
	}
	next.Input[workflowNodeSessionModeKey] = mode
	if mode == RouterSessionModeContinue {
		next.SessionKey = key
	}
	next.BindingVersion = row.BindingVersion
	if next.SessionKey != row.SessionKey || mode == RouterSessionModeNew {
		next.BindingVersion++
	}
	retried, changed, err := store.requeueNode(repairCtx, run, row, next, "")
	if err != nil {
		return RunflowNode{}, err
	}
	if !changed {
		return RunflowNode{}, ErrRunflowNodeNotActionable
	}
	if _, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: WorkflowEventNodeRetried, NodeID: row.NodeID, RunflowNodeID: retried.ID, Payload: map[string]any{"execution_gen": retried.ExecutionGen, "reason": "project_repair", "session_mode": mode}}); err != nil {
		return RunflowNode{}, err
	}
	_ = store.AddEvent(ctx, TaskEvent{ID: newID("event"), TaskID: task.ID, Type: "workflow_node_retried", Payload: eventPayload(map[string]any{"graph_node_id": row.NodeID, "node_id": retried.ID, "execution_gen": retried.ExecutionGen, "reason": "project_repair", "session_mode": mode}), CreatedAt: time.Now().UTC()})
	if repairGate.hit {
		// 满额：返修指令已排队（节点重排 + project_exec_queue），任务保持 pending，
		// 释放后补位放行再唤醒，不抢占在跑任务。
		return retried, nil
	}
	if err = s.WakeRunflow(ctx, rootID, taskID, "project_repair"); err != nil {
		return RunflowNode{}, err
	}
	return retried, nil
}

// projectRepairGuardKey limits the additional transaction guard to this path.
type projectRepairGuardKey struct{}

func guardProjectRepairTx(ctx context.Context, tx *sql.Tx, run *Runflow, row RunflowNode, now time.Time) error {
	bound, err := runflowIDForTaskTx(ctx, tx, run.TaskID)
	if err != nil {
		return err
	}
	// Legacy workflow bindings can omit runflow_id. Resolve the latest run just
	// as runflowForTask does, while still holding the SQLite writer lock.
	if bound == "" {
		var engine string
		if err := tx.QueryRowContext(ctx, `SELECT engine FROM task_execution_engines WHERE task_id=?`, run.TaskID).Scan(&engine); err != nil {
			return err
		}
		if engine != EngineWorkflow {
			return ErrRunflowNodeNotActionable
		}
		if err := tx.QueryRowContext(ctx, `SELECT id FROM runflows WHERE task_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1`, run.TaskID).Scan(&bound); err != nil {
			return err
		}
	}
	if bound != run.ID {
		return fmt.Errorf("%w: current run changed", ErrRunflowNodeNotActionable)
	}
	if err := guardOtherRunningRuns(ctx, tx, run); err != nil {
		return err
	}
	open, err := listOpenRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	if !projectRepairOpenAllowed(run, row, open, nil) {
		return fmt.Errorf("%w: run has active or waiting nodes", ErrRunflowNodeNotActionable)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pending_asks WHERE task_id=? AND kind=? AND status IN ('pending','answering','approved','executing','execution_unknown') AND (status IN ('executing','execution_unknown') OR expires_at='' OR expires_at>?)`, run.TaskID, PendingAskKindQuestion, formatPendingAskTime(now)).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("%w: task has an unanswered question", ErrRunflowNodeNotActionable)
	}
	// 项目并发闸（Task-306）：返修是重新开始执行，在 writer lock 内原子判定；
	// 满额时节点照常重排、任务保持 pending 并登记排队，提交后由补位放行，
	// 不抢占在跑任务，也不整单回滚吞掉返修指令。
	gate := repairGateFrom(ctx)
	if err := gateProjectExecInTx(ctx, tx, run.TaskID, now, gate); err != nil {
		return err
	}
	if gate != nil && gate.hit {
		return nil
	}
	stamp := now.Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?, updated_at=?, started_at=CASE WHEN started_at='' THEN ? ELSE started_at END, archived_at='', archive_dismissed_at='', completed_at='' WHERE id=? AND status=?`, StatusRunning, stamp, stamp, run.TaskID, StatusPending)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: task is no longer pending", ErrRunflowNodeNotActionable)
	}
	return nil
}
