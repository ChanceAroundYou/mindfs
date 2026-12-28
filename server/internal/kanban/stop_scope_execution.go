package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// BindStopScopeWorker 把一次 Worker 身份（delegation/actor）绑定到任务上的
// 节点尝试。撤权时按此表逐条调用 WorkerGate/Pool；旧身份此后不能再领取、
// 发消息或继续写入。
func (s *Service) BindStopScopeWorker(ctx context.Context, rootID, taskID, runflowNodeID, delegationID, actor string) error {
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	delegationID = strings.TrimSpace(delegationID)
	actor = strings.TrimSpace(actor)
	if rootID == "" || taskID == "" || delegationID == "" || actor == "" {
		return fmt.Errorf("%w: root, task, delegation and actor required", ErrStopScopeInvalid)
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return err
	}
	sessionKey := ""
	if runflowNodeID != "" {
		_ = store.db.QueryRowContext(ctx, `SELECT session_key FROM runflow_nodes WHERE id=?`, runflowNodeID).Scan(&sessionKey)
	}
	now := formatProjectTime(time.Now().UTC())
	_, err = store.db.ExecContext(ctx, `INSERT INTO stop_scope_workers(
task_id,delegation_id,root_id,runflow_node_id,session_key,actor,state,revocation_json,scope_id,created_at,updated_at)
VALUES(?,?,?,?,?,?,'bound','','',?,?)
ON CONFLICT(task_id,delegation_id) DO UPDATE SET
 root_id=excluded.root_id, runflow_node_id=excluded.runflow_node_id,
 session_key=excluded.session_key, actor=excluded.actor, updated_at=excluded.updated_at
 WHERE stop_scope_workers.state='bound'`,
		taskID, delegationID, rootID, runflowNodeID, sessionKey, actor, now, now)
	if err != nil {
		return fmt.Errorf("stop scope: bind worker: %w", err)
	}
	return nil
}

type stopScopeWorkerRow struct {
	TaskID, DelegationID, RootID, RunflowNodeID, SessionKey, Actor, State, RevocationJSON, ScopeID string
}

func loadStopScopeWorkers(ctx context.Context, store *TaskStore, taskID string) ([]stopScopeWorkerRow, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT task_id,delegation_id,root_id,runflow_node_id,session_key,actor,state,revocation_json,scope_id
FROM stop_scope_workers WHERE task_id=? ORDER BY delegation_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []stopScopeWorkerRow
	for rows.Next() {
		var w stopScopeWorkerRow
		if err := rows.Scan(&w.TaskID, &w.DelegationID, &w.RootID, &w.RunflowNodeID, &w.SessionKey, &w.Actor, &w.State, &w.RevocationJSON, &w.ScopeID); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func persistStopScopeWorker(ctx context.Context, store *TaskStore, row stopScopeWorkerRow, rev StopScopeWorkerRevocation, scopeID string) error {
	raw, _ := json.Marshal(rev)
	row.State = rev.State
	row.RevocationJSON = string(raw)
	row.ScopeID = scopeID
	_, err := store.db.ExecContext(ctx, `UPDATE stop_scope_workers SET state=?, revocation_json=?, scope_id=?, updated_at=?
WHERE task_id=? AND delegation_id=?`, row.State, row.RevocationJSON, row.ScopeID,
		formatProjectTime(time.Now().UTC()), row.TaskID, row.DelegationID)
	return err
}

type stopScopeRevokeFilter struct {
	all                 bool
	sessionKey, runID   string
	nodeRunID, nodeID   string
	workerNodeID, actor string
}

func (f stopScopeRevokeFilter) matchesWorker(w stopScopeWorkerRow) bool {
	if f.all {
		return true
	}
	if f.nodeRunID != "" && w.RunflowNodeID == f.nodeRunID {
		return true
	}
	if f.nodeID != "" && w.RunflowNodeID == f.nodeID {
		return true
	}
	return f.sessionKey != "" && w.SessionKey == f.sessionKey
}

func (s *Service) revokeStopScopeDeliveries(ctx context.Context, store *TaskStore, req StopScopeRequest, res *StopScopeResult, filter stopScopeRevokeFilter) error {
	rootID, taskID, reason := req.RootID, req.TaskID, req.Reason
	if filter.all {
		n, err := store.ProjectInbox().RevokeTask(ctx, rootID, taskID, reason)
		if err != nil {
			return err
		}
		res.RevokedInbox += int(n)
	} else if filter.sessionKey != "" {
		receipts, err := store.ProjectInbox().ListReceipts(ctx, ProjectInboxScope{RootID: rootID, TaskID: taskID}, "")
		if err != nil {
			return err
		}
		seen := map[string]struct{}{}
		for _, r := range receipts {
			if r.SessionKey != filter.sessionKey || (r.State != ProjectInboxReceived && r.State != ProjectInboxConsumed) {
				continue
			}
			key := r.RootID + "\x00" + r.ProjectID + "\x00" + r.SessionKey + "\x00" + r.TaskID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			n, err := store.ProjectInbox().RevokeScope(ctx, ProjectInboxScope{RootID: r.RootID, ProjectID: r.ProjectID, SessionKey: r.SessionKey, TaskID: r.TaskID}, reason)
			if err != nil {
				return err
			}
			res.RevokedInbox += int(n)
		}
	}
	waits, err := store.ProjectWait().ListWaits(ctx, ProjectWaitListFilter{RootID: rootID, TaskID: taskID, Status: ProjectWaitStatusWaiting})
	if err != nil {
		return err
	}
	for _, wait := range waits {
		if !filter.all {
			matched := filter.sessionKey != "" && wait.SessionKey == filter.sessionKey
			if !matched && filter.runID != "" && wait.RunID == filter.runID && filter.sessionKey == "" {
				matched = true
			}
			if !matched {
				continue
			}
		}
		_, changed, err := store.ProjectWait().CancelWait(ctx, wait.WaitID, reason)
		if err != nil {
			return err
		}
		if changed {
			res.CancelledWaits++
		}
	}
	comments, err := store.ListOpenWorkflowComments(ctx, taskID)
	if err != nil {
		return err
	}
	for _, c := range comments {
		if !filter.all && c.RunflowNodeID != filter.nodeRunID && c.RunflowNodeID != filter.nodeID &&
			(filter.sessionKey == "" || c.SessionKey != filter.sessionKey) {
			continue
		}
		if err := store.SetWorkflowCommentStatus(ctx, taskID, c.CommentID, ContinueRequestBlocked, c.RunflowNodeID, c.SessionKey); err != nil {
			return err
		}
		res.BlockedComments++
	}
	pending, err := store.MessageQueue().ListPending(ctx, taskID)
	if err != nil {
		return err
	}
	for _, msg := range pending {
		if msg.State != MessageStateQueued && msg.State != MessageStatePendingPhase && msg.State != MessageStateNeedsUser {
			continue
		}
		if !filter.all && msg.NodeRunID != filter.nodeRunID && msg.NodeID != filter.nodeID &&
			(filter.sessionKey == "" || msg.TargetSessionKey != filter.sessionKey) {
			continue
		}
		changed, err := store.MessageQueue().SetMessageState(ctx, msg.ID, MessageStateBlocked)
		if err != nil {
			return err
		}
		if changed {
			res.BlockedMessages++
		}
	}
	workers, err := loadStopScopeWorkers(ctx, store, taskID)
	if err != nil {
		return err
	}
	revoker := stopScopePorts.revoker(store.db)
	if revoker == nil {
		revoker = s.WorkerRevoker
	}
	for _, row := range workers {
		if !filter.matchesWorker(row) {
			continue
		}
		if row.State == "revoked" {
			var existing StopScopeWorkerRevocation
			if json.Unmarshal([]byte(row.RevocationJSON), &existing) == nil {
				res.WorkerRevocations = append(res.WorkerRevocations, existing)
			}
			continue
		}
		rev := StopScopeWorkerRevocation{DelegationID: row.DelegationID, Actor: row.Actor}
		if revoker == nil {
			rev.State = "unconfirmed"
			rev.Fact = "worker revoker unavailable"
			addUnconfirmedResource(res, "worker:"+row.DelegationID)
		} else {
			got, err := revoker.RevokeWorker(row.DelegationID, row.Actor)
			if err != nil {
				rev.State = "unconfirmed"
				rev.Fact = "worker revocation failed: " + err.Error()
				addUnconfirmedResource(res, "worker:"+row.DelegationID)
			} else {
				rev.Revoked = got.Revoked
				rev.RevokedLeases = got.RevokedLeases
				rev.PendingWriters = got.PendingWriters
				rev.Isolated = got.Isolated
				rev.State = "unconfirmed"
				if got.Isolated {
					rev.State = "revoked"
				}
				rev.Fact = fmt.Sprintf("revoked=%v leases=%d pending_writers=%d isolated=%v", got.Revoked, got.RevokedLeases, got.PendingWriters, got.Isolated)
				if !got.Isolated || got.PendingWriters > 0 {
					addUnconfirmedResource(res, "worker:"+row.DelegationID)
				}
			}
		}
		if err := persistStopScopeWorker(ctx, store, row, rev, req.ScopeID); err != nil {
			return err
		}
		res.WorkerRevocations = append(res.WorkerRevocations, rev)
	}
	return nil
}

// sealAndRevokeTerminal 在任务状态写入终态之前封板并撤销旧身份与投递。
func (s *Service) sealAndRevokeTerminal(ctx context.Context, store *TaskStore, task Task, status, reason string) (string, StopScopeResult, error) {
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return "", StopScopeResult{}, err
	}
	scopeID := "terminal:" + task.ID
	now := time.Now().UTC()
	scope := StopScope{
		ScopeID: scopeID, RootID: task.RootID, TaskID: task.ID,
		Kind: stopScopeKindTerminal, State: StopScopeStateSealed, Terminal: true,
		TerminalStatus: status, Reason: strings.TrimSpace(reason), Actor: "operator",
		ResultJSON: "{}", CreatedAt: now, UpdatedAt: now,
	}
	if existing, err := loadStopScope(ctx, store.db, scopeID); err == nil {
		scope.CreatedAt = existing.CreatedAt
		if scope.CreatedAt.IsZero() {
			scope.CreatedAt = now
		}
	}
	if err := writeStopScope(ctx, store.db, scope); err != nil {
		return "", StopScopeResult{}, err
	}
	res := StopScopeResult{Scope: scope, Confirmed: true}
	req := StopScopeRequest{ScopeID: scopeID, Kind: StopScopeCancelTask, RootID: task.RootID, TaskID: task.ID, Reason: scope.Reason, Actor: "operator"}
	filter := stopScopeRevokeFilter{all: true}
	if err := s.revokeStopScopeDeliveries(ctx, store, req, &res, filter); err != nil {
		return scopeID, res, err
	}
	if err := s.stopExternalJobsForTask(ctx, store, req, &res, "", ""); err != nil {
		return scopeID, res, err
	}
	res.Confirmed = len(res.UnconfirmedResources) == 0
	// Persist the revocation outcome before projecting the terminal task. A crash
	// between these steps must not turn an unverified seal into proof of isolation.
	if err := s.confirmStopScopeResult(ctx, store, res); err != nil {
		return scopeID, res, err
	}
	return scopeID, res, nil
}

func (s *Service) confirmStopScopeResult(ctx context.Context, store *TaskStore, res StopScopeResult) error {
	// A completion from an earlier seal must not overwrite a later reopen or
	// a newer decision. Only the exact seal whose revocation ran may be updated.
	expected := formatProjectTime(res.Scope.UpdatedAt)
	res.Scope.UpdatedAt = time.Now().UTC()
	if res.Confirmed {
		res.Scope.State = StopScopeStateConfirmed
		res.Scope.ConfirmedAt = res.Scope.UpdatedAt
	} else {
		res.Scope.State = StopScopeStateSealed
		res.Scope.ConfirmedAt = time.Time{}
	}
	raw, _ := json.Marshal(res)
	confirmedAt := ""
	if res.Confirmed {
		confirmedAt = formatProjectTime(res.Scope.ConfirmedAt)
	}
	_, err := store.db.ExecContext(ctx, `UPDATE stop_scopes SET state=?,result_json=?,updated_at=?,confirmed_at=?
WHERE scope_id=? AND state='sealed' AND updated_at=? AND terminal_status=? AND actor=?`,
		res.Scope.State, string(raw), formatProjectTime(res.Scope.UpdatedAt), confirmedAt,
		res.Scope.ScopeID, expected, res.Scope.TerminalStatus, res.Scope.Actor)
	return err
}

// sealStopRunIfNeeded 为暂停/停轮建立调度闸并撤权；批量停止动作已经封过
// stop_run 时直接复用，不重复发外部请求或 Worker 撤权。
func (s *Service) sealStopRunIfNeeded(ctx context.Context, store *TaskStore, task Task, reason, eventType string) error {
	if eventType != "task_paused" && eventType != "run_cancelled_by_router" {
		return nil
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return err
	}
	scopes, err := stopScopeActiveForTask(ctx, store.db, task.ID)
	if err != nil {
		return err
	}
	for _, sc := range scopes {
		if sc.Kind == string(StopScopeStopRun) && !sc.Terminal {
			return nil
		}
	}
	now := time.Now().UTC()
	scope := StopScope{
		ScopeID: newID("stop_run"), RootID: task.RootID, TaskID: task.ID,
		Kind: string(StopScopeStopRun), State: StopScopeStateSealed,
		Reason: strings.TrimSpace(reason), Actor: "operator", ResultJSON: "{}",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := writeStopScope(ctx, store.db, scope); err != nil {
		return err
	}
	res := StopScopeResult{Scope: scope, Confirmed: true}
	req := StopScopeRequest{ScopeID: scope.ScopeID, Kind: StopScopeStopRun, RootID: task.RootID, TaskID: task.ID, Reason: scope.Reason, Actor: "operator"}
	if err := s.revokeStopScopeDeliveries(ctx, store, req, &res, stopScopeRevokeFilter{all: true}); err != nil {
		return err
	}
	if err := s.stopExternalJobsForTask(ctx, store, req, &res, "", ""); err != nil {
		return err
	}
	res.Confirmed = len(res.UnconfirmedResources) == 0
	return s.confirmStopScopeResult(ctx, store, res)
}

func (s *Service) reauthorizeNonTerminalStopScopes(ctx context.Context, store *TaskStore, taskID string) error {
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return err
	}
	_, err := store.db.ExecContext(ctx, `UPDATE stop_scopes SET state=?, updated_at=? WHERE task_id=? AND terminal=0 AND state IN (?,?)`,
		StopScopeStateReauthorized, formatProjectTime(time.Now().UTC()), strings.TrimSpace(taskID),
		StopScopeStateSealed, StopScopeStateConfirmed)
	return err
}

func (s *Service) confirmTerminalStopScopeAfterProjection(ctx context.Context, store *TaskStore, taskID, reason string) error {
	task, err := store.GetTask(ctx, taskID)
	if err != nil || !isTerminalStatus(task.Status) {
		return err
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return err
	}
	scope, err := loadStopScope(ctx, store.db, "terminal:"+task.ID)
	if err == nil && (scope.State == StopScopeStateConfirmed ||
		(scope.State == StopScopeStateSealed && scope.ResultJSON != "" && scope.ResultJSON != "{}")) {
		// 已经由终态封板路径处理并留下结果（含未确认资源事实），不再重复调撤权端口。
		return nil
	}
	scopeID, res, err := s.sealAndRevokeTerminal(ctx, store, task, task.Status, reason)
	if err != nil {
		return err
	}
	_ = scopeID
	return s.confirmStopScopeResult(ctx, store, res)
}

// stopScopeBlocksAttempt 检查是否存在封住本次节点尝试的停止范围。终态任务
// 一律拒绝；stop_run 封当前轮；cancel_node 按节点与 execution_gen 封旧尝试。
func (s *Service) stopScopeBlocksAttempt(ctx context.Context, store *TaskStore, run *Runflow, nr RunflowNode) (bool, string, error) {
	if store == nil || store.db == nil || run == nil {
		return false, "", nil
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return true, "stop scope schema unavailable", err
	}
	if task, err := store.GetTask(ctx, run.TaskID); err == nil && isTerminalStatus(task.Status) {
		return true, "task " + task.Status, nil
	}
	scopes, err := stopScopeActiveForTask(ctx, store.db, run.TaskID)
	if err != nil {
		return true, "stop scope query failed", err
	}
	for _, sc := range scopes {
		switch StopScopeKind(sc.Kind) {
		case StopScopeCancelTask, stopScopeKindTerminal:
			return true, sc.ScopeID, nil
		case StopScopeStopRun:
			if sc.RunID == "" || sc.RunID == run.ID {
				return true, sc.ScopeID, nil
			}
		case StopScopeCancelNode:
			if sc.RunflowNodeID == "" {
				continue
			}
			if sc.RunflowNodeID != nr.ID && sc.RunflowNodeID != nr.NodeID {
				continue
			}
			if sc.ExecutionGen == 0 || sc.ExecutionGen == nr.ExecutionGen {
				return true, sc.ScopeID, nil
			}
		}
	}
	return false, "", nil
}

func (s *Service) abortWorkflowAttemptForStopScope(ctx context.Context, store *TaskStore, nr RunflowNode, reason string) (RunflowNode, error) {
	actx := context.WithoutCancel(ctx)
	unlock := s.lockWorkflowNodeFinish(nr.ID)
	changed, err := store.CancelRunflowNode(actx, nr, "stop scope: "+reason)
	unlock()
	if err != nil {
		return nr, fmt.Errorf("%w: %s (%v)", ErrStopScopeSealed, reason, err)
	}
	if changed {
		_, _ = NewPendingAskStore(store.db).EndOpenWorkflowQuestionAsksForRunflowNode(actx, nr.ID, "stop scope: "+reason)
	}
	current, rerr := store.RunflowNodeByID(actx, nr.ID)
	if rerr != nil {
		return nr, fmt.Errorf("%w: %s", ErrStopScopeSealed, reason)
	}
	// 旧尝试只结清占用，不能投递留言或写回迟到结果。最后一行落定后
	// 重新检查工作树收尾条件，仍有在途或未认领的下游时由既有守卫保留。
	if changed && current.Status == RunflowNodeCancelled && current.LoopPath == "" {
		if run, err := store.RunflowByID(actx, current.RunID); err == nil {
			if task, err := store.GetTask(actx, run.TaskID); err == nil && isTerminalStatus(task.Status) {
				s.maybeAutoFinishWorktree(actx, task.RootID, task.ID)
			}
		}
	}
	return current, fmt.Errorf("%w: %s", ErrStopScopeSealed, reason)
}

// enforceStopScopeForAttempt 是 workflow_executor 的统一调度/收尾闸。abort=true
// 时会把仍为 pending/running 的旧行 CAS 成 cancelled，迟到结果不能落 success。
func (s *Service) enforceStopScopeForAttempt(ctx context.Context, store *TaskStore, run *Runflow, nr RunflowNode, abort bool) (RunflowNode, error) {
	blocked, why, err := s.stopScopeBlocksAttempt(ctx, store, run, nr)
	if err != nil {
		return nr, err
	}
	if !blocked {
		return nr, nil
	}
	if !abort || nr.ID == "" || nr.Status == RunflowNodeCancelled {
		return nr, fmt.Errorf("%w: %s", ErrStopScopeSealed, why)
	}
	return s.abortWorkflowAttemptForStopScope(ctx, store, nr, why)
}

// 已成功的任务只确认在途节点退出，不提交迟到的输出，也不重启工作流。
func settledStopScopeResult(ctx context.Context, store *TaskStore, run *Runflow, out RunflowNode, err error) (RunflowNode, error) {
	if errors.Is(err, ErrStopScopeSealed) && out.Status == RunflowNodeCancelled && run != nil {
		if task, e := store.GetTask(ctx, run.TaskID); e == nil && task.Status == StatusSuccess {
			return out, nil
		}
	}
	return out, err
}

// rejectActiveTerminalScope prevents scheduling side effects before the SQL
// trigger gets the chance to reject an attempted restart.
func rejectActiveTerminalScope(ctx context.Context, store *TaskStore, taskID string) error {
	var sealed bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND terminal=1 AND state IN ('sealed','confirmed'))`, taskID).Scan(&sealed); err != nil {
		return err
	}
	if sealed {
		return fmt.Errorf("%w: terminal:%s", ErrStopScopeSealed, taskID)
	}
	return nil
}
