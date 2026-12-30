package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// TaskWakeTarget 是已核实的本机普通会话。来源与任务同事务登记，绝不从
// Worker、任务正文、最近打开的会话或同名项目推断接收方。
type TaskWakeTarget struct{ UserID, SessionKey string }

func (t TaskWakeTarget) valid() bool {
	return strings.TrimSpace(t.UserID) != "" && strings.TrimSpace(t.SessionKey) != ""
}

type TaskWakeEvent struct {
	TaskID, RunID, Reason       string
	EventID, NodeRunID, Summary string
	Number                      int
	RootID, Phase               string
	Attempt, At, Version        string
	// AskID 是 awaiting_user 唤醒对应的原问题号（Task-306）：Router 凭它精确
	// 绑定原问题、任务与当前 Run，不必事后自查 pending 造成代次竞态。
	AskID string
}

type TaskWakeBatch struct {
	TaskWakeTarget
	RootID, RequestID string
	Events            []TaskWakeEvent
}

type TaskWakeResult int

const (
	TaskWakeBusy      TaskWakeResult = iota // 尚未提交，可与后来的事件合并
	TaskWakeSubmitted                       // 已进入会话通道，仍需查原请求
	TaskWakeDelivered                       // 有持久收件证据，不代表已验收
	TaskWakeClosed                          // 目标已归档、关闭或换绑
)

type TaskWakeDelivery func(context.Context, TaskWakeBatch) (TaskWakeResult, error)

const taskWakeSource ProjectWaitSourceKind = "task_change"
const taskWakeRoute = `{"kind":"dispatch_session"}`

func (p *ProjectWaitStore) registerTaskWake(ctx context.Context, tx *sql.Tx, root, task string, to TaskWakeTarget, cursor string, now time.Time) error {
	_, err := p.insertWaitTx(ctx, tx, ProjectWaitRegistration{
		// task_id 是等待者的执行范围。派发会话独立于 Worker，
		// 任务只作观察源，否则封板会在写入成功前一并撤销主控的等待。
		RootID: root, SessionKey: to.SessionKey, OwnerRef: "task-wake:" + to.UserID, Mode: ProjectWaitModeAny,
		Target: []byte(taskWakeRoute), Cursor: cursor, Conditions: []ProjectWaitConditionSpec{{ConditionID: "change", SourceKind: taskWakeSource, SourceID: task}},
	}, now)
	return err
}

type taskWakeRow struct {
	TaskWakeEvent
	target                               TaskWakeTarget
	waitID, cursor, wakeID, request, due string
	attempts                             int
	legacyVersion                        string
	observedAttempt                      *string // Non-nil even for the first (unversioned) attempt.
	executionStarted                     time.Time
	project                              *projectTaskWakeTarget
	projectTarget                        []byte
}

// 只取本账户、本根的派发等待。设备库还包含其他项目、其他类型的等待。
// 先关 rows 再查任务，兼容 SQLite 单连接。
func (store *TaskStore) taskWakeRows(ctx context.Context, user string) ([]taskWakeRow, error) {
	if err := store.ProjectWait().ensure(); err != nil {
		return nil, err
	}
	return store.taskWakeRowsFor(ctx, store.db, user, "")
}

func (store *TaskStore) taskWakeRowsFor(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, user, task string) ([]taskWakeRow, error) {
	args := []any{store.root.ID, "task-wake:" + user, taskWakeRoute, "project-task-wake:" + user, taskWakeSource}
	query := `SELECT w.wait_id,w.session_key,c.source_id,w.cursor,
 COALESCE(q.wakeup_id,''),COALESCE(q.claimed_by,''),COALESCE(q.due_at,''),COALESCE(q.attempts,0),w.target_json
 FROM project_waits w
 JOIN project_wait_conditions c ON c.wait_id=w.wait_id AND c.condition_id='change' AND c.source_kind='task_change'
 LEFT JOIN project_wait_wakeups q ON w.wait_id=q.wait_id
 WHERE w.task_id='' AND w.root_id=? AND ((w.owner_ref=? AND w.target_json=?) OR w.owner_ref=?) AND w.paused=0 AND w.session_key!=''
 AND (w.status='waiting' OR (q.source_kind=? AND q.status IN ('pending','claimed')))
`
	if task != "" {
		query += " AND c.source_id=?"
		args = append(args, task)
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY w.session_key,w.created_at,w.wait_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskWakeRow
	for rows.Next() {
		var r taskWakeRow
		r.target.UserID = user
		var target string
		if err := rows.Scan(&r.waitID, &r.target.SessionKey, &r.TaskID, &r.cursor, &r.wakeID, &r.request, &r.due, &r.attempts, &target); err != nil {
			return nil, err
		}
		if target != taskWakeRoute {
			var p projectTaskWakeTarget
			if json.Unmarshal([]byte(target), &p) != nil || p.Kind != "project_task_wake" {
				continue
			}
			r.project, r.projectTarget = &p, []byte(target)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// taskWakeFact 不读取对话或模型输出。变化键只取与判断有关的事实，不用
// 卡片 updated_at 或巡检时间桶，否则同一故障会反复启动模型。
func (s *Service) taskWakeFact(ctx context.Context, store *TaskStore, r *taskWakeRow, now time.Time) (version string, closed bool, err error) {
	var status, lastError, archived, control, ask, updated, mainSession, started string
	keepPending := false
	defer func() {
		if err != nil || keepPending {
			return
		}
		err = store.taskWakeStallClearAllPending(ctx, r.TaskID, now)
	}()
	err = store.db.QueryRowContext(ctx, `SELECT t.task_number,t.status,t.last_error,t.archived_at,t.updated_at,t.main_session_key,t.started_at,
 COALESCE(e.runflow_id,''),
 COALESCE((SELECT type FROM task_events WHERE task_id=t.id AND type IN ('task_paused','resumed','task_failed','cancelled','completed','reopened') ORDER BY rowid DESC LIMIT 1),''),
 COALESCE((SELECT id FROM pending_asks WHERE task_id=t.id AND status='pending' AND kind=?
 AND (runflow_id='' OR runflow_id=e.runflow_id) ORDER BY rowid DESC LIMIT 1),'')
 FROM tasks t LEFT JOIN task_execution_engines e ON e.task_id=t.id WHERE t.root_id=? AND t.id=?`, string(PendingAskKindQuestion), store.root.ID, r.TaskID).
		Scan(&r.Number, &status, &lastError, &archived, &updated, &mainSession, &started, &r.RunID, &control, &ask)
	if errors.Is(err, sql.ErrNoRows) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if archived != "" || control == "task_paused" {
		return "", true, nil
	}
	var evidence string
	var runNodes []RunflowNode
	switch {
	case status == StatusCancelled:
		// Fail 与 Cancel 共用终态。状态先于事件入库，窗口内先保留等待。
		if control != "task_failed" {
			return "", control == "cancelled" || now.Sub(parseProjectWaitTime(updated)) > time.Minute, nil
		}
		r.Reason = "task_failed"
	case status == StatusSuccess:
		r.Reason = "success"
	case ask != "":
		r.Reason = "awaiting_user"
		r.AskID = ask
		evidence = ask
	case lastError != "":
		r.Reason = "task_error"
		evidence = lastError
	case r.RunID != "":
		run, err := store.RunflowByID(ctx, r.RunID)
		if err != nil {
			return "", false, err
		}
		if run.TaskID != r.TaskID {
			return "", false, errors.New("task wake: run binding mismatch")
		}
		nodes, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return "", false, err
		}
		runNodes = nodes
		switch run.RunflowStatus(nodes, false) {
		case NodeFail:
			r.Reason = "run_failed"
		case NodeSuccess:
			if status == StatusPending {
				r.Reason = "review"
			}
		}
		latest := workflowLatestTopLevelRunflowNodes(nodes)
		for _, n := range run.Graph.Nodes {
			row := latest[n.ID]
			if row.Status == NodeFail {
				evidence += row.ID + ";"
			}
			if row.Status == NodePending && row.PendingReason == RunflowNodePendingReasonRecoveryRequired {
				r.Reason = "recovery_required"
				evidence += row.ID + ";"
			}
		}
	}
	if r.Reason == "" && status == StatusRunning {
		owned, stallVersion, keep, stallErr := s.taskWakeStallFact(ctx, store, r, started, mainSession, runNodes, status, now)
		if stallErr != nil {
			return "", false, stallErr
		}
		if owned {
			if stallVersion == "" {
				keepPending = keep
				return "", false, nil
			}
			keepPending = true
			return stallVersion, false, nil
		}
	}
	if r.Reason == "" && status == StatusRunning && r.RunID == "" && mainSession != "" {
		if last, known := s.SessionTurnWatermark(store.root.ID, mainSession); known && now.Sub(last) >= taskHealthStallAfter {
			r.Reason = "stalled_turn"
			evidence = mainSession
		}
	}
	if r.Reason == "" && status == StatusRunning {
		health, err := s.taskHealthInputFor(ctx, store, store.root.ID, taskHealthTask{ID: r.TaskID, Status: status}, now)
		if err != nil {
			return "", false, err
		}
		switch classifyTaskHealth(health) {
		case taskHealthStalledTurn:
			stale := stalestReply(health.Replies, now)
			if stale.RunID == r.RunID {
				r.Reason = "stalled_turn"
				evidence = stale.SessionKey
			}
		case taskHealthOrphaned:
			if now.Sub(parseProjectWaitTime(updated)) >= taskHealthStallAfter {
				r.Reason = "orphaned"
			}
		}
	}
	if r.Reason == "" {
		return "", false, nil
	}
	// Approval may be created and settled between consecutive observations.
	// Only the executed acceptance for this exact Run and generation advances
	// review. A pending proposal is not evidence of a completed step.
	if r.project != nil && r.Reason == "review" {
		var receipt string
		err = store.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT id FROM pending_asks
 WHERE root_id=? AND task_id=? AND kind='approval' AND action_kind='project.record_acceptance'
 AND status='executed' AND decided_by='user' AND user_id=decided_user_id
 AND json_extract(execution_result_json,'$.run_id')=?
 AND json_extract(action_precondition_json,'$.cutover_generation')=CAST(? AS TEXT)
 ORDER BY rowid DESC LIMIT 1),'')`, store.root.ID, r.TaskID, r.RunID, r.project.Generation).Scan(&receipt)
		if err != nil {
			return "", false, err
		}
		evidence += receipt
	}
	keepPending = r.Reason == "stalled_turn" || r.Reason == "stalled_no_progress"
	legacy := fmt.Sprintf("%x", sha256.Sum256([]byte(r.RunID+"\x00"+r.Reason+"\x00"+evidence)))
	if r.RunID != "" && (r.Reason == "review" || r.Reason == "run_failed" || r.Reason == "success" || r.Reason == "recovery_required") {
		if runNodes == nil {
			runNodes, err = store.ListRunflowNodes(ctx, r.RunID)
			if err != nil {
				return "", false, err
			}
		}
		attempt, started := taskWakeExecutionIdentity(runNodes)
		r.observedAttempt = &attempt
		if attempt != "" {
			r.Attempt, r.legacyVersion, r.executionStarted = attempt, legacy, started
			r.Version = fmt.Sprintf("%x", sha256.Sum256([]byte(legacy+"\x00"+attempt)))
			return r.Version, false, nil
		}
	}
	return legacy, false, nil
}

// TaskWakeSubscription 只回读本会话的活动订阅。已结束、未登记或无法确认
// 时不提供自动唤醒承诺，也不向旁观者暴露原会话编号。
func (s *Service) TaskWakeSubscription(ctx context.Context, root, task string, target TaskWakeTarget) (string, error) {
	if !target.valid() {
		return "", nil
	}
	store, err := s.taskStore(root)
	if err != nil {
		return "", err
	}
	if err := store.ProjectWait().ensure(); err != nil {
		return "", err
	}
	var state string
	err = store.db.QueryRowContext(ctx, `SELECT CASE WHEN w.status='waiting' THEN 'waiting'
 WHEN q.last_error!='' THEN 'retrying' ELSE q.status END
 FROM project_waits w
 JOIN project_wait_conditions c ON c.wait_id=w.wait_id AND c.condition_id='change' AND c.source_kind='task_change'
 LEFT JOIN project_wait_wakeups q ON q.wait_id=w.wait_id
 JOIN tasks t ON t.root_id=w.root_id AND t.id=c.source_id
 WHERE w.task_id='' AND w.root_id=? AND c.source_id=? AND w.owner_ref=? AND w.session_key=? AND w.target_json=?
 AND w.paused=0 AND t.archived_at='' AND t.status!='cancelled'
 AND (w.status='waiting' OR q.status IN ('pending','claimed')) LIMIT 1`,
		root, task, "task-wake:"+target.UserID, target.SessionKey, taskWakeRoute).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return state, err
}

// taskWakeExecutionIdentity describes the whole node generation vector; a maximum
// alone would miss a retry of a different node already below that maximum.
func taskWakeExecutionIdentity(nodes []RunflowNode) (string, time.Time) {
	var parts []string
	var started time.Time
	changed := false
	for _, n := range nodes {
		parts = append(parts, fmt.Sprintf("%q:%d", n.ID, n.ExecutionGen))
		if n.ExecutionGen > 0 {
			changed = true
			if n.StartedAt.After(started) {
				started = n.StartedAt
			}
		}
	}
	if !changed {
		return "", time.Time{}
	}
	sort.Strings(parts)
	return fmt.Sprintf("gen:%x", sha256.Sum256([]byte(strings.Join(parts, ",")))), started
}
