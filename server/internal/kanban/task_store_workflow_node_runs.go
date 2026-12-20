package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrRunflowNodeNotFound = errors.New("workflow node run not found on this task node")

// ErrRunflowNodeNotQueued is returned when a queued→running transition is
// lost to another actor (cancelled/finished first). Callers treat it as "this
// row is already somebody else's outcome", never as a reason to run a turn.
var ErrRunflowNodeNotQueued = errors.New("workflow node run is not queued")

const runflowNodeColumns = `id,run_id,node_id,loop_path,iteration,attempt,agent,model,capability_basis,session_key,binding_version,execution_gen,status,input_json,output_json,started_at,finished_at,prev_attempt_id,worktree_id,worktree_path,worktree_branch,not_before`

// runflowNodeColumnsQualified 是 join 查询用的列名变体：workflow_runs 也有
// id，裸列名会歧义。
const runflowNodeColumnsQualified = `nr.id,nr.run_id,nr.node_id,nr.loop_path,nr.iteration,nr.attempt,nr.agent,nr.model,nr.capability_basis,nr.session_key,nr.binding_version,nr.execution_gen,nr.status,nr.input_json,nr.output_json,nr.started_at,nr.finished_at,nr.prev_attempt_id,nr.worktree_id,nr.worktree_path,nr.worktree_branch,nr.not_before`

func scanRunflowNode(row interface{ Scan(...any) error }) (*RunflowNode, error) {
	var n RunflowNode
	var input, output, started, finished string
	if err := row.Scan(&n.ID, &n.RunID, &n.NodeID, &n.LoopPath, &n.Iteration, &n.Attempt, &n.Agent, &n.Model, &n.CapabilityBasis, &n.SessionKey, &n.BindingVersion, &n.ExecutionGen, &n.Status, &input, &output, &started, &finished, &n.PrevAttemptID, &n.WorktreeID, &n.WorktreePath, &n.WorktreeBranch, &n.NotBefore); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRunflowNodeNotFound
		}
		return nil, err
	}
	var err error
	if n.Input, err = unmarshalWorkflowJSON[map[string]any](input); err != nil {
		return nil, err
	}
	if n.Output, err = unmarshalWorkflowJSON[map[string]any](output); err != nil {
		return nil, err
	}
	if started != "" {
		n.StartedAt, _ = time.Parse(time.RFC3339Nano, started)
	}
	if finished != "" {
		n.FinishedAt, _ = time.Parse(time.RFC3339Nano, finished)
	}
	return &n, nil
}

// RunflowNodeByKey loads the canonical row for a RunflowNode unique key.
func (s *TaskStore) RunflowNodeByKey(ctx context.Context, runID, nodeID, loopPath string, iteration, attempt int) (RunflowNode, error) {
	node, err := scanRunflowNode(s.db.QueryRowContext(ctx,
		`SELECT `+runflowNodeColumns+` FROM workflow_node_runs WHERE run_id=? AND node_id=? AND loop_path=? AND iteration=? AND attempt=?`,
		runID, nodeID, loopPath, iteration, attempt))
	if err != nil {
		return RunflowNode{}, err
	}
	return *node, nil
}

// SetRunflowNodeNotBefore 写/清一行的配额挂起时刻（空串 = 立即可跑）。
// 只有仍是 queued 的行会被改：已经跑起来的行不该被扫描重新拉回。
func (s *TaskStore) SetRunflowNodeNotBefore(ctx context.Context, id, notBefore string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE workflow_node_runs SET not_before=?, updated_at=? WHERE id=? AND status=?`,
		strings.TrimSpace(notBefore), time.Now().UTC().Format(time.RFC3339Nano), id, RunflowNodeQueued)
	return err
}

// LatestWorkflowWorkerSession 找这个任务最近一次真正跑过 Agent 的节点会话。
//
// message_agent 默认投给它：节点各有 worktree，续聊必须回到那个会话与目录，
// 只投任务主会话会让上下文与工作目录都断掉。没有带会话的节点时返回 ok=false，
// 调用方回落到任务主会话。
func (s *TaskStore) LatestWorkflowWorkerSession(ctx context.Context, taskID string) (RunflowNode, bool, error) {
	node, err := scanRunflowNode(s.db.QueryRowContext(ctx,
		`SELECT `+runflowNodeColumnsQualified+`
		 FROM workflow_node_runs nr
		 JOIN workflow_runs wr ON wr.id = nr.run_id
		 WHERE wr.task_id = ? AND nr.session_key <> ''
         AND NOT EXISTS (SELECT 1 FROM workflow_node_runs newer
             WHERE newer.run_id=nr.run_id AND newer.node_id=nr.node_id
             AND newer.loop_path=nr.loop_path AND newer.iteration=nr.iteration
             AND newer.attempt>nr.attempt)
		 ORDER BY nr.updated_at DESC, nr.id DESC LIMIT 1`,
		strings.TrimSpace(taskID)))
	if err != nil {
		if errors.Is(err, ErrRunflowNodeNotFound) {
			return RunflowNode{}, false, nil
		}
		return RunflowNode{}, false, err
	}
	return *node, true, nil
}

// RunflowNodeBySessionKey 找这个任务下某会话当前绑定的活动 RunflowNode。
// ask_user 事件只带 session_key；工作流节点的提问卡要靠它绑定 run/node 证据。
func (s *TaskStore) RunflowNodeBySessionKey(ctx context.Context, taskID, sessionKey string) (RunflowNode, error) {
	node, err := scanRunflowNode(s.db.QueryRowContext(ctx,
		`SELECT `+runflowNodeColumnsQualified+`
		 FROM workflow_node_runs nr
		 JOIN workflow_runs wr ON wr.id = nr.run_id
		 WHERE wr.task_id = ? AND nr.session_key = ? AND nr.status IN (?, ?)
		 ORDER BY nr.created_at DESC, nr.id DESC LIMIT 1`,
		strings.TrimSpace(taskID), strings.TrimSpace(sessionKey), RunflowNodeRunning, RunflowNodeWaitingUser))
	if err != nil {
		return RunflowNode{}, err
	}
	return *node, nil
}

// ClaimRunflowNode atomically claims the unique RunflowNode key
// (run_id,node_id,loop_path,iteration,attempt). Exactly one concurrent caller
// gets claimed=true; every other caller receives the already-persisted row with
// claimed=false. The claim is a single DB statement and never calls a Runner:
// external turns start only after the caller observes claimed=true.
func (s *TaskStore) ClaimRunflowNode(ctx context.Context, n RunflowNode) (RunflowNode, bool, error) {
	if strings.TrimSpace(n.ID) == "" || strings.TrimSpace(n.RunID) == "" || strings.TrimSpace(n.NodeID) == "" {
		return RunflowNode{}, false, errors.New("workflow node run id, run id and node id required")
	}
	if n.Attempt < 1 {
		return RunflowNode{}, false, errors.New("workflow node run attempt must be >= 1")
	}
	if strings.TrimSpace(n.Status) == "" {
		return RunflowNode{}, false, errors.New("workflow node run status required")
	}
	input, err := marshalWorkflowJSON(n.Input)
	if err != nil {
		return RunflowNode{}, false, err
	}
	output, err := marshalWorkflowJSON(n.Output)
	if err != nil {
		return RunflowNode{}, false, err
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	started, finished := "", ""
	if !n.StartedAt.IsZero() {
		started = n.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	if !n.FinishedAt.IsZero() {
		finished = n.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RunflowNode{}, false, err
	}
	defer tx.Rollback()
	result, err := advanceLoopNodeTx(ctx, tx, &n, input, output, started, finished, stamp)
	if err == nil && result == nil {
		result, err = tx.ExecContext(ctx,
			`INSERT INTO workflow_node_runs(id,run_id,node_id,loop_path,iteration,attempt,agent,model,capability_basis,session_key,binding_version,execution_gen,status,input_json,output_json,started_at,finished_at,prev_attempt_id,worktree_id,worktree_path,worktree_branch,not_before,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,node_id,loop_path,iteration,attempt) DO NOTHING`,
			n.ID, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt, n.Agent, n.Model, n.CapabilityBasis, n.SessionKey, n.BindingVersion, n.ExecutionGen, n.Status, input, output, started, finished, n.PrevAttemptID, n.WorktreeID, n.WorktreePath, n.WorktreeBranch, n.NotBefore, stamp, stamp)
	}
	if err != nil {
		return RunflowNode{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if inserted == 1 {
		// 账本与 claim 同事务：没有 queued 事件的行等于没有赢家。
		if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
			RunID: n.RunID, Type: WorkflowEventNodeQueued, NodeID: n.NodeID, RunflowNodeID: n.ID,
			Attempt: n.Attempt, Payload: map[string]any{
				"status": n.Status, "agent": n.Agent,
				"model": n.Model, "capability_basis": n.CapabilityBasis,
			}, CreatedAt: now,
		}); err != nil {
			return RunflowNode{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return RunflowNode{}, false, err
		}
		return n, true, nil
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return RunflowNode{}, false, err
	}
	existing, err := s.RunflowNodeByKey(ctx, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt)
	if err != nil {
		return RunflowNode{}, false, err
	}
	return existing, false, nil
}

// BeginRunflowNode moves a claimed row queued→running and records the
// started event in the same transaction. A rejected transition returns an
// error so the caller never starts an external turn on a row it does not own.
func (s *TaskStore) BeginRunflowNode(ctx context.Context, runflowNode RunflowNode, startedAt time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stamp := startedAt.UTC().Format(time.RFC3339Nano)
	// D7/终态与暂停：driver 在步首看过任务状态之后，操作员的 complete/fail/
	// cancel/pause 仍可能落库。把闸门放在 queued→running 的同一条 UPDATE 里，
	// 才不会出现「检查通过 → 开始外部回合」的窗口。终态/暂停任务永远不启动
	// 新的 Agent 回合，残留的 queued 行只是历史，不会被重新派发。
	res, err := tx.ExecContext(ctx,
		`UPDATE workflow_node_runs SET status=?, started_at=?, updated_at=? WHERE id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=? AND EXISTS (
			SELECT 1 FROM workflow_runs wr JOIN tasks t ON t.id = wr.task_id
			WHERE wr.id = workflow_node_runs.run_id AND t.status NOT IN (?,?,?,?)
		)`,
		RunflowNodeRunning, stamp, stamp, runflowNode.ID, RunflowNodeQueued, runflowNode.SessionKey, runflowNode.BindingVersion, runflowNode.ExecutionGen,
		StatusSuccess, StatusFail, StatusCancelled, StatusPaused)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("%w: %s cannot transition to running (row not queued or task paused/terminal)", ErrRunflowNodeNotQueued, runflowNode.ID)
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: runflowNode.RunID, Type: WorkflowEventNodeStarted, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Attempt: runflowNode.Attempt, Payload: map[string]any{
			"agent": runflowNode.Agent,
			"model": runflowNode.Model, "capability_basis": runflowNode.CapabilityBasis,
		}, CreatedAt: startedAt,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// BindWorkflowNodeSession persists the session identity before the external
// turn starts, so a crash mid-turn still points recovery at the transcript.
func (s *TaskStore) BindWorkflowNodeSession(ctx context.Context, runflowNode RunflowNode, sessionKey string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `UPDATE workflow_node_runs SET session_key=?, updated_at=? WHERE id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=?`,
		sessionKey, now, runflowNode.ID, RunflowNodeRunning, runflowNode.SessionKey, runflowNode.BindingVersion, runflowNode.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot bind session while not running", runflowNode.ID)
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: runflowNode.RunID, Type: WorkflowEventNodeSessionBound, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Attempt: runflowNode.Attempt, Payload: map[string]any{"session_key": sessionKey},
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// BindWorkflowNodeWorktree persists the RunflowNode's durable ownership of an
// independent worktree (D16). It only applies to a running row: binding after
// the turn ended would describe a workspace the node never used.
func (s *TaskStore) BindWorkflowNodeWorktree(ctx context.Context, runflowNode RunflowNode, entry WorktreeEntry) error {
	entry, err := normalizeWorktreeEntry(entry)
	if err != nil {
		return err
	}
	if entry.RunflowNodeID != runflowNode.ID {
		return fmt.Errorf("worktree %s owner %q does not match node run %q", entry.WorktreeID, entry.RunflowNodeID, runflowNode.ID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`UPDATE workflow_node_runs SET worktree_id=?, worktree_path=?, worktree_branch=?, updated_at=? WHERE id=? AND status=? AND binding_version=? AND execution_gen=?`,
		entry.WorktreeID, entry.Path, entry.Branch, now, runflowNode.ID, RunflowNodeRunning, runflowNode.BindingVersion, runflowNode.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot bind worktree while not running", runflowNode.ID)
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: runflowNode.RunID, Type: WorkflowEventNodeWorktreeBound, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Attempt: runflowNode.Attempt, Payload: map[string]any{
			"worktree_id": entry.WorktreeID, "path": entry.Path, "branch": entry.Branch,
		}, CreatedAt: time.Now().UTC(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// FinishRunflowNode moves running→terminal/waiting and records the result
// event atomically. Only a row still observed as running may finish, so a
// duplicate callback cannot overwrite the first outcome.
func (s *TaskStore) FinishRunflowNode(ctx context.Context, runflowNode RunflowNode, status string, output map[string]any, finishedAt time.Time, eventType string, payload map[string]any) error {
	allowed := false
	switch status {
	case RunflowNodePending, RunflowNodeSuccess, RunflowNodeFail, RunflowNodeWaitingUser, RunflowNodeUnknown, RunflowNodeCancelled:
		allowed = true
	}
	if !allowed {
		return fmt.Errorf("invalid workflow node terminal status %q", status)
	}
	outputJSON, err := marshalWorkflowJSON(output)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stamp := finishedAt.UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`UPDATE workflow_node_runs SET status=?, output_json=?, finished_at=?, updated_at=? WHERE id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=?`,
		status, outputJSON, stamp, stamp, runflowNode.ID, RunflowNodeRunning, runflowNode.SessionKey, runflowNode.BindingVersion, runflowNode.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot finish from a non-running state or stale session", runflowNode.ID)
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: runflowNode.RunID, Type: eventType, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Attempt: runflowNode.Attempt, Payload: payload, CreatedAt: finishedAt,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// LatestWorkflowNodeSessionKey returns the most recent bound session for the
// same run/node/loop path so session_reuse_policy=same_stage can continue it.
// No earlier binding is a normal state, not an error.
func (s *TaskStore) LatestWorkflowNodeSessionKey(ctx context.Context, runID, nodeID, loopPath string) (string, error) {
	var key string
	err := s.db.QueryRowContext(ctx,
		`SELECT session_key FROM workflow_node_runs WHERE run_id=? AND node_id=? AND loop_path=? AND session_key<>'' ORDER BY iteration DESC,attempt DESC LIMIT 1`,
		runID, nodeID, loopPath).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return key, nil
}

// ListRunflowIDsWithUnknownNodes 找出「有 unknown 行、需要回填投影」的 Run。
//
// 启动对账原来只看 queued/running 行，所以 #86 那种已经停下、甚至任务早已收尾的
// 历史 Run 永远不会被扫到（投影 0 个节点、回复一直转圈）。按 unknown 行反查是
// 唯一不依赖「还有 open 行」的入口。
func (s *TaskStore) ListRunflowIDsWithUnknownNodes(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT run_id FROM workflow_node_runs WHERE status IN (?, ?) ORDER BY run_id`,
		RunflowNodeUnknown, RunflowNodeCancelled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RunflowIDsByNodeSessionKey returns every historical Run that bound the session to a RunflowNode.
func (s *TaskStore) RunflowIDsByNodeSessionKey(ctx context.Context, sessionKey string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT run_id FROM workflow_node_runs WHERE session_key=? ORDER BY run_id`,
		strings.TrimSpace(sessionKey))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RunflowNodeBySessionKeyForRun resolves historical as well as active node bindings.
func (s *TaskStore) RunflowNodeBySessionKeyForRun(ctx context.Context, runID, sessionKey string) (RunflowNode, error) {
	node, err := scanRunflowNode(s.db.QueryRowContext(ctx,
		`SELECT `+runflowNodeColumns+` FROM workflow_node_runs WHERE run_id=? AND session_key=? ORDER BY attempt DESC, created_at DESC LIMIT 1`,
		runID, sessionKey))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RunflowNode{}, ErrRunflowNodeNotFound
		}
		return RunflowNode{}, err
	}
	return *node, nil
}

func (s *TaskStore) ListRunflowNodes(ctx context.Context, runID string) ([]RunflowNode, error) {
	return listRunflowNodes(ctx, s.db, runID)
}

func listRunflowNodes(ctx context.Context, store interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, runID string) ([]RunflowNode, error) {
	rows, err := store.QueryContext(ctx, `SELECT `+runflowNodeColumns+` FROM workflow_node_runs WHERE run_id=? ORDER BY created_at,node_id,loop_path,iteration,attempt`, runID)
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

func (s *TaskStore) UpsertRunflowNode(ctx context.Context, n RunflowNode) error {
	input, err := marshalWorkflowJSON(n.Input)
	if err != nil {
		return err
	}
	output, err := marshalWorkflowJSON(n.Output)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	started, finished := "", ""
	if !n.StartedAt.IsZero() {
		started = n.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	if !n.FinishedAt.IsZero() {
		finished = n.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO workflow_node_runs(id,run_id,node_id,loop_path,iteration,attempt,agent,model,capability_basis,session_key,binding_version,execution_gen,status,input_json,output_json,started_at,finished_at,prev_attempt_id,worktree_id,worktree_path,worktree_branch,not_before,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET agent=excluded.agent,model=excluded.model,capability_basis=excluded.capability_basis,session_key=excluded.session_key,status=excluded.status,input_json=excluded.input_json,output_json=excluded.output_json,started_at=excluded.started_at,finished_at=excluded.finished_at,prev_attempt_id=excluded.prev_attempt_id,worktree_id=excluded.worktree_id,worktree_path=excluded.worktree_path,worktree_branch=excluded.worktree_branch,not_before=excluded.not_before,updated_at=excluded.updated_at`, n.ID, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt, n.Agent, n.Model, n.CapabilityBasis, n.SessionKey, n.BindingVersion, n.ExecutionGen, n.Status, input, output, started, finished, n.PrevAttemptID, n.WorktreeID, n.WorktreePath, n.WorktreeBranch, n.NotBefore, now, now)
	return err
}

// RunSessionKeys 列出这一轮 Run 绑定过的会话：Run 自己那条共享会话，加上各
// RunflowNode 上绑定的会话（去重、丢弃空串）。用量差分只统计这些会话的账本行。
func (s *TaskStore) RunSessionKeys(ctx context.Context, runID string) ([]string, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_key FROM workflow_runs WHERE id = ? AND session_key != ''
		UNION
		SELECT session_key FROM workflow_node_runs WHERE run_id = ? AND session_key != ''`,
		runID, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}
