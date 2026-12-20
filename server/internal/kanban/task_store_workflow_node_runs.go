package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrWorkflowNodeRunNotFound = errors.New("workflow node run not found on this task node")

// ErrWorkflowNodeRunNotQueued is returned when a queued→running transition is
// lost to another actor (cancelled/finished first). Callers treat it as "this
// row is already somebody else's outcome", never as a reason to run a turn.
var ErrWorkflowNodeRunNotQueued = errors.New("workflow node run is not queued")

const workflowNodeRunColumns = `id,run_id,node_id,loop_path,iteration,attempt,agent,model,capability_basis,session_key,binding_version,execution_gen,status,input_json,output_json,started_at,finished_at,prev_attempt_id,worktree_id,worktree_path,worktree_branch,not_before`

// workflowNodeRunColumnsQualified 是 join 查询用的列名变体：workflow_runs 也有
// id，裸列名会歧义。
const workflowNodeRunColumnsQualified = `nr.id,nr.run_id,nr.node_id,nr.loop_path,nr.iteration,nr.attempt,nr.agent,nr.model,nr.capability_basis,nr.session_key,nr.binding_version,nr.execution_gen,nr.status,nr.input_json,nr.output_json,nr.started_at,nr.finished_at,nr.prev_attempt_id,nr.worktree_id,nr.worktree_path,nr.worktree_branch,nr.not_before`

func scanWorkflowNodeRun(row interface{ Scan(...any) error }) (*NodeRun, error) {
	var n NodeRun
	var input, output, started, finished string
	if err := row.Scan(&n.ID, &n.RunID, &n.NodeID, &n.LoopPath, &n.Iteration, &n.Attempt, &n.Agent, &n.Model, &n.CapabilityBasis, &n.SessionKey, &n.BindingVersion, &n.ExecutionGen, &n.Status, &input, &output, &started, &finished, &n.PrevAttemptID, &n.WorktreeID, &n.WorktreePath, &n.WorktreeBranch, &n.NotBefore); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrWorkflowNodeRunNotFound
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

// WorkflowNodeRunByKey loads the canonical row for a NodeRun unique key.
func (s *TaskStore) WorkflowNodeRunByKey(ctx context.Context, runID, nodeID, loopPath string, iteration, attempt int) (NodeRun, error) {
	node, err := scanWorkflowNodeRun(s.db.QueryRowContext(ctx,
		`SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE run_id=? AND node_id=? AND loop_path=? AND iteration=? AND attempt=?`,
		runID, nodeID, loopPath, iteration, attempt))
	if err != nil {
		return NodeRun{}, err
	}
	return *node, nil
}

// SetWorkflowNodeRunNotBefore 写/清一行的配额挂起时刻（空串 = 立即可跑）。
// 只有仍是 queued 的行会被改：已经跑起来的行不该被扫描重新拉回。
func (s *TaskStore) SetWorkflowNodeRunNotBefore(ctx context.Context, id, notBefore string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE workflow_node_runs SET not_before=?, updated_at=? WHERE id=? AND status=?`,
		strings.TrimSpace(notBefore), time.Now().UTC().Format(time.RFC3339Nano), id, NodeRunQueued)
	return err
}

// LatestWorkflowWorkerSession 找这个任务最近一次真正跑过 Agent 的节点会话。
//
// message_agent 默认投给它：节点各有 worktree，续聊必须回到那个会话与目录，
// 只投任务主会话会让上下文与工作目录都断掉。没有带会话的节点时返回 ok=false，
// 调用方回落到任务主会话。
func (s *TaskStore) LatestWorkflowWorkerSession(ctx context.Context, taskID string) (NodeRun, bool, error) {
	node, err := scanWorkflowNodeRun(s.db.QueryRowContext(ctx,
		`SELECT `+workflowNodeRunColumnsQualified+`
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
		if errors.Is(err, ErrWorkflowNodeRunNotFound) {
			return NodeRun{}, false, nil
		}
		return NodeRun{}, false, err
	}
	return *node, true, nil
}

// WorkflowNodeRunBySessionKey 找这个任务下某会话当前绑定的活动 NodeRun。
// ask_user 事件只带 session_key；工作流节点的提问卡要靠它绑定 run/node 证据。
func (s *TaskStore) WorkflowNodeRunBySessionKey(ctx context.Context, taskID, sessionKey string) (NodeRun, error) {
	node, err := scanWorkflowNodeRun(s.db.QueryRowContext(ctx,
		`SELECT `+workflowNodeRunColumnsQualified+`
		 FROM workflow_node_runs nr
		 JOIN workflow_runs wr ON wr.id = nr.run_id
		 WHERE wr.task_id = ? AND nr.session_key = ? AND nr.status IN (?, ?)
		 ORDER BY nr.created_at DESC, nr.id DESC LIMIT 1`,
		strings.TrimSpace(taskID), strings.TrimSpace(sessionKey), NodeRunRunning, NodeRunWaitingUser))
	if err != nil {
		return NodeRun{}, err
	}
	return *node, nil
}

// ClaimWorkflowNodeRun atomically claims the unique NodeRun key
// (run_id,node_id,loop_path,iteration,attempt). Exactly one concurrent caller
// gets claimed=true; every other caller receives the already-persisted row with
// claimed=false. The claim is a single DB statement and never calls a Runner:
// external turns start only after the caller observes claimed=true.
func (s *TaskStore) ClaimWorkflowNodeRun(ctx context.Context, n NodeRun) (NodeRun, bool, error) {
	return s.claimWorkflowNodeRun(ctx, n, nil)
}

func (s *TaskStore) claimWorkflowNodeRun(ctx context.Context, n NodeRun, previous *NodeRun) (NodeRun, bool, error) {
	if strings.TrimSpace(n.ID) == "" || strings.TrimSpace(n.RunID) == "" || strings.TrimSpace(n.NodeID) == "" {
		return NodeRun{}, false, errors.New("workflow node run id, run id and node id required")
	}
	if n.Attempt < 1 {
		return NodeRun{}, false, errors.New("workflow node run attempt must be >= 1")
	}
	if strings.TrimSpace(n.Status) == "" {
		return NodeRun{}, false, errors.New("workflow node run status required")
	}
	input, err := marshalWorkflowJSON(n.Input)
	if err != nil {
		return NodeRun{}, false, err
	}
	output, err := marshalWorkflowJSON(n.Output)
	if err != nil {
		return NodeRun{}, false, err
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
		return NodeRun{}, false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx,
		`INSERT INTO workflow_node_runs(id,run_id,node_id,loop_path,iteration,attempt,agent,model,capability_basis,session_key,binding_version,execution_gen,status,input_json,output_json,started_at,finished_at,prev_attempt_id,worktree_id,worktree_path,worktree_branch,not_before,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,node_id,loop_path,iteration,attempt) DO NOTHING`,
		n.ID, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt, n.Agent, n.Model, n.CapabilityBasis, n.SessionKey, n.BindingVersion, n.ExecutionGen, n.Status, input, output, started, finished, n.PrevAttemptID, n.WorktreeID, n.WorktreePath, n.WorktreeBranch, n.NotBefore, stamp, stamp)
	if err != nil {
		return NodeRun{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return NodeRun{}, false, err
	}
	if inserted == 1 {
		// 在写事务内复核来源，切换会话与创建下一次尝试只能有一个赢。
		if previous != nil {
			var valid bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_node_runs WHERE id=? AND run_id=? AND node_id=? AND session_key=? AND binding_version=? AND execution_gen=? AND status=?)`, previous.ID, n.RunID, n.NodeID, previous.SessionKey, previous.BindingVersion, previous.ExecutionGen, previous.Status).Scan(&valid)
			if err != nil {
				return NodeRun{}, false, err
			}
			if !valid {
				return NodeRun{}, false, errors.New("workflow node attempt or binding changed")
			}
		}
		// 账本与 claim 同事务：没有 queued 事件的行等于没有赢家。
		if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
			RunID: n.RunID, Type: WorkflowEventNodeQueued, NodeID: n.NodeID, NodeRunID: n.ID,
			Attempt: n.Attempt, Payload: map[string]any{
				"status": n.Status, "agent": n.Agent,
				"model": n.Model, "capability_basis": n.CapabilityBasis,
			}, CreatedAt: now,
		}); err != nil {
			return NodeRun{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return NodeRun{}, false, err
		}
		return n, true, nil
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return NodeRun{}, false, err
	}
	existing, err := s.WorkflowNodeRunByKey(ctx, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt)
	if err != nil {
		return NodeRun{}, false, err
	}
	return existing, false, nil
}

// BeginWorkflowNodeRun moves a claimed row queued→running and records the
// started event in the same transaction. A rejected transition returns an
// error so the caller never starts an external turn on a row it does not own.
func (s *TaskStore) BeginWorkflowNodeRun(ctx context.Context, nodeRun NodeRun, startedAt time.Time) error {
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
		NodeRunRunning, stamp, stamp, nodeRun.ID, NodeRunQueued, nodeRun.SessionKey, nodeRun.BindingVersion, nodeRun.ExecutionGen,
		StatusSuccess, StatusFail, StatusCancelled, StatusPaused)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("%w: %s cannot transition to running (row not queued or task paused/terminal)", ErrWorkflowNodeRunNotQueued, nodeRun.ID)
	}
	if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: nodeRun.RunID, Type: WorkflowEventNodeStarted, NodeID: nodeRun.NodeID, NodeRunID: nodeRun.ID,
		Attempt: nodeRun.Attempt, Payload: map[string]any{
			"agent": nodeRun.Agent,
			"model": nodeRun.Model, "capability_basis": nodeRun.CapabilityBasis,
		}, CreatedAt: startedAt,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// BindWorkflowNodeSession persists the session identity before the external
// turn starts, so a crash mid-turn still points recovery at the transcript.
func (s *TaskStore) BindWorkflowNodeSession(ctx context.Context, nodeRun NodeRun, sessionKey string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `UPDATE workflow_node_runs SET session_key=?, updated_at=? WHERE id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=?`,
		sessionKey, now, nodeRun.ID, NodeRunRunning, nodeRun.SessionKey, nodeRun.BindingVersion, nodeRun.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot bind session while not running", nodeRun.ID)
	}
	if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: nodeRun.RunID, Type: WorkflowEventNodeSessionBound, NodeID: nodeRun.NodeID, NodeRunID: nodeRun.ID,
		Attempt: nodeRun.Attempt, Payload: map[string]any{"session_key": sessionKey},
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// BindWorkflowNodeWorktree persists the NodeRun's durable ownership of an
// independent worktree (D16). It only applies to a running row: binding after
// the turn ended would describe a workspace the node never used.
func (s *TaskStore) BindWorkflowNodeWorktree(ctx context.Context, nodeRun NodeRun, entry WorktreeEntry) error {
	entry, err := normalizeWorktreeEntry(entry)
	if err != nil {
		return err
	}
	if entry.NodeRunID != nodeRun.ID {
		return fmt.Errorf("worktree %s owner %q does not match node run %q", entry.WorktreeID, entry.NodeRunID, nodeRun.ID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`UPDATE workflow_node_runs SET worktree_id=?, worktree_path=?, worktree_branch=?, updated_at=? WHERE id=? AND status=? AND binding_version=? AND execution_gen=?`,
		entry.WorktreeID, entry.Path, entry.Branch, now, nodeRun.ID, NodeRunRunning, nodeRun.BindingVersion, nodeRun.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot bind worktree while not running", nodeRun.ID)
	}
	if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: nodeRun.RunID, Type: WorkflowEventNodeWorktreeBound, NodeID: nodeRun.NodeID, NodeRunID: nodeRun.ID,
		Attempt: nodeRun.Attempt, Payload: map[string]any{
			"worktree_id": entry.WorktreeID, "path": entry.Path, "branch": entry.Branch,
		}, CreatedAt: time.Now().UTC(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// FinishWorkflowNodeRun moves running→terminal/waiting and records the result
// event atomically. Only a row still observed as running may finish, so a
// duplicate callback cannot overwrite the first outcome.
func (s *TaskStore) FinishWorkflowNodeRun(ctx context.Context, nodeRun NodeRun, status string, output map[string]any, finishedAt time.Time, eventType string, payload map[string]any) error {
	allowed := false
	switch status {
	case NodeRunSuccess, NodeRunFail, NodeRunWaitingUser, NodeRunUnknown, NodeRunCancelled:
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
		status, outputJSON, stamp, stamp, nodeRun.ID, NodeRunRunning, nodeRun.SessionKey, nodeRun.BindingVersion, nodeRun.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot finish from a non-running state or stale session", nodeRun.ID)
	}
	if _, err := appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: nodeRun.RunID, Type: eventType, NodeID: nodeRun.NodeID, NodeRunID: nodeRun.ID,
		Attempt: nodeRun.Attempt, Payload: payload, CreatedAt: finishedAt,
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

// ListWorkflowRunIDsWithUnknownNodes 找出「有 unknown 行、需要回填投影」的 Run。
//
// 启动对账原来只看 queued/running 行，所以 #86 那种已经停下、甚至任务早已收尾的
// 历史 Run 永远不会被扫到（投影 0 个节点、回复一直转圈）。按 unknown 行反查是
// 唯一不依赖「还有 open 行」的入口。
func (s *TaskStore) ListWorkflowRunIDsWithUnknownNodes(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT run_id FROM workflow_node_runs WHERE status IN (?, ?) ORDER BY run_id`,
		NodeRunUnknown, NodeRunCancelled)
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

// WorkflowRunIDsByNodeSessionKey returns every historical Run that bound the session to a NodeRun.
func (s *TaskStore) WorkflowRunIDsByNodeSessionKey(ctx context.Context, sessionKey string) ([]string, error) {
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

// WorkflowNodeRunBySessionKeyForRun resolves historical as well as active node bindings.
func (s *TaskStore) WorkflowNodeRunBySessionKeyForRun(ctx context.Context, runID, sessionKey string) (NodeRun, error) {
	node, err := scanWorkflowNodeRun(s.db.QueryRowContext(ctx,
		`SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE run_id=? AND session_key=? ORDER BY attempt DESC, created_at DESC LIMIT 1`,
		runID, sessionKey))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return NodeRun{}, ErrWorkflowNodeRunNotFound
		}
		return NodeRun{}, err
	}
	return *node, nil
}

func (s *TaskStore) ListWorkflowNodeRuns(ctx context.Context, runID string) ([]NodeRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE run_id=? ORDER BY created_at,node_id,loop_path,iteration,attempt`, runID)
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

func (s *TaskStore) UpsertWorkflowNodeRun(ctx context.Context, n NodeRun) error {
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
// NodeRun 上绑定的会话（去重、丢弃空串）。用量差分只统计这些会话的账本行。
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
