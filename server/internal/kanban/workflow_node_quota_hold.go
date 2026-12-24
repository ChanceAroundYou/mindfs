package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// supervisionMaxHoldsPerRun 是同一轮 Run 允许的配额挂起次数。配额挂起本身不改变
// 任务状态（它会自己到点继续），但上游一直不给额度时不能永远「等 15 分钟再试」：
// 额度用完说明这件事已经需要人介入，才转 waiting_user。
const supervisionMaxHoldsPerRun = 3

// ErrQuotaHoldsExhausted 是「这一轮 Run 的配额挂起额度已用完」的类型化拒绝。
// 调用方（自动补做、监管动作）据此区分别的失败，不要把它当普通错误重试。
var ErrQuotaHoldsExhausted = errors.New("workflow run quota hold budget is exhausted")

// IsQuotaHoldsExhausted 供上层判断一次重试被拒是因为额度用完（需要人）而不是
// 节点本来就不能重试。
func IsQuotaHoldsExhausted(err error) bool {
	return errors.Is(err, ErrQuotaHoldsExhausted)
}

// IncrementRunflowHolds 给这一轮 Run 记一次配额挂起，返回记账之后的使用次数
// 与是否记上：超过 cap 时返回 (false, used, nil) 且不写库 —— 额度用完这一下不许
// 把计数继续推高，否则提示行会读成 N/4。used 是**记账后**的计数（成功时是刚占的
// 那一次，拒绝时是当前已用满的值），提示行的「第 N/3 次」直接用它，不必再猜。
// 单条 UPDATE 自增，不读-改-写整行，因此与引擎的 SaveRunflow 互不覆盖。
func (s *TaskStore) IncrementRunflowHolds(ctx context.Context, runID string, cap int) (bool, int, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false, 0, errors.New("workflow run id required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE runflows SET holds_used = holds_used + 1 WHERE id=? AND holds_used < ?`, runID, cap)
	if err != nil {
		return false, 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, 0, err
	} else if n == 0 {
		// 行不存在也是 0：区分「额度用完」与「没有这轮 Run」，后者是真的错。
		var used int
		if err := s.db.QueryRowContext(ctx, `SELECT holds_used FROM runflows WHERE id=?`, runID).Scan(&used); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, 0, ErrRunflowNotFound
			}
			return false, 0, err
		}
		return false, used, nil
	}
	var used int
	if err := s.db.QueryRowContext(ctx, `SELECT holds_used FROM runflows WHERE id=?`, runID).Scan(&used); err != nil {
		return true, 0, err
	}
	return true, used, nil
}

// quotaHoldNoticeID 让「同一次挂起」的提示行幂等：节点行 ID 在一次 Run 里唯一
// （run_id,node_id,loop_path,iteration,attempt 唯一），重放会命中同一行。
func quotaHoldNoticeID(runflowNodeID string) string {
	return "quota-hold:" + strings.TrimSpace(runflowNodeID)
}

// quotaHoldNoticeBody 是给用户看的那一行。时间统一写 UTC：挂起的判定、释放与
// 上游配额窗口都是 UTC，界面里换成本地时间反而对不上「几点恢复」。
func quotaHoldNoticeBody(nodeID, until string, used, cap int) string {
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(until))
	stamp := strings.TrimSpace(until)
	if err == nil {
		stamp = at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return fmt.Sprintf("节点 %s 撞到用量上限，已挂起到 %s，到点自动继续（本 Run 第 %d/%d 次）。", nodeID, stamp, used, cap)
}

func quotaHoldsExhaustedBody(cap int) string {
	return fmt.Sprintf("本 Run 的配额挂起额度已用完（%d/%d），节点需要你介入：上游仍在限额，自动等待已停止。", cap, cap)
}

// noteQuotaHold 落一条确定性的配额挂起通知（幂等）。与 noteCompletionSystemRow
// 同一套收口：AddEventOnce 按事件 ID 去重，看板刷新走 task.updated。
//
// G-WTQ 退役：不再写 task_activities 活动行 —— 结构化真值是 task_events；
// 额度用完那条的可见投影由 setTaskStatus 的 quota_holds_exhausted 事件承担
// （调用方不再重复落通知）。
func (s *Service) noteQuotaHold(ctx context.Context, store *TaskStore, task Task, id, body, decisionID, severity, class string) {
	if s == nil || store == nil {
		return
	}
	created, err := store.AddEventOnce(ctx, TaskEvent{
		ID:        id,
		TaskID:    task.ID,
		Type:      TaskEventQuotaHold,
		Payload:   eventPayload(map[string]any{"notice_id": id, "body": body, "decision_id": decisionID, "severity": severity, "class": class}),
		CreatedAt: time.Now().UTC(),
	})
	if err != nil || !created {
		return
	}
	s.NotifyTaskCardChanged(ctx, task.RootID, task.ID)
}

// RunflowQuotaHold 是一次配额挂起的持久化结果。Already 表示同一节点行的
// 挂起已经记账，本次是重放而不是新的额度占用。
type RunflowQuotaHold struct {
	RunID     string `json:"run_id"`
	NodeRunID string `json:"node_run_id"`
	NodeID    string `json:"node_id"`
	TaskID    string `json:"task_id,omitempty"`
	Until     string `json:"until,omitempty"`
	Used      int    `json:"used"`
	Cap       int    `json:"cap"`
	Granted   bool   `json:"granted"`
	Already   bool   `json:"already"`
	NoticeID  string `json:"notice_id,omitempty"`
}

// ErrQuotaHoldClaimNotFound 表示还没有为该节点行记录过配额挂起。
var ErrQuotaHoldClaimNotFound = errors.New("workflow quota hold claim not found")

const schemaWorkflowQuotaHoldClaims = `
CREATE TABLE IF NOT EXISTS workflow_quota_hold_claims (
  runflow_node_id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  until TEXT NOT NULL DEFAULT '',
  used INTEGER NOT NULL DEFAULT 0,
  cap INTEGER NOT NULL DEFAULT 0,
  granted INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
`

var (
	quotaHoldMigrateMu sync.Mutex
	quotaHoldMigrated  = map[*sql.DB]struct{}{}
)

func ensureQuotaHoldSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("workflow quota hold: store not initialized")
	}
	quotaHoldMigrateMu.Lock()
	_, done := quotaHoldMigrated[db]
	quotaHoldMigrateMu.Unlock()
	if done {
		return nil
	}
	if _, err := db.Exec(schemaWorkflowQuotaHoldClaims); err != nil {
		return fmt.Errorf("workflow quota hold: ensure schema: %w", err)
	}
	quotaHoldMigrateMu.Lock()
	quotaHoldMigrated[db] = struct{}{}
	quotaHoldMigrateMu.Unlock()
	return nil
}

func (s *TaskStore) quotaHoldNow() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func scanQuotaHoldClaim(row scanner) (RunflowQuotaHold, error) {
	var hold RunflowQuotaHold
	var granted, used, capVal int
	var createdAt string
	if err := row.Scan(&hold.NodeRunID, &hold.RunID, &hold.NodeID, &hold.TaskID,
		&hold.Until, &used, &capVal, &granted, &createdAt); err != nil {
		return RunflowQuotaHold{}, err
	}
	hold.Used = used
	hold.Cap = capVal
	hold.Granted = granted != 0
	if hold.Granted {
		hold.NoticeID = quotaHoldNoticeID(hold.NodeRunID)
	}
	return hold, nil
}

func loadQuotaHoldClaim(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, nodeRunID string) (RunflowQuotaHold, error) {
	row := q.QueryRowContext(ctx, `
SELECT runflow_node_id, run_id, node_id, task_id, until, used, cap, granted, created_at
FROM workflow_quota_hold_claims WHERE runflow_node_id=?`, nodeRunID)
	hold, err := scanQuotaHoldClaim(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RunflowQuotaHold{}, ErrQuotaHoldClaimNotFound
	}
	return hold, err
}

// RecordRunflowQuotaHold 在同一事务里记账请求节点行的额度占用并返回已占用的
// 次数。同一节点行重放返回原记账（Already=true），绝不重复推高 holds_used；
// 崩溃可能发生在记账之后、提示行落库之前，调用方可用
// RecoverRunflowQuotaHoldNotice 只补缺失通知，不再次占额度。
func (s *TaskStore) RecordRunflowQuotaHold(ctx context.Context, runID, nodeRunID, nodeID, until string, cap int) (RunflowQuotaHold, error) {
	runID = strings.TrimSpace(runID)
	nodeRunID = strings.TrimSpace(nodeRunID)
	nodeID = strings.TrimSpace(nodeID)
	until = strings.TrimSpace(until)
	if runID == "" || nodeRunID == "" {
		return RunflowQuotaHold{}, errors.New("workflow quota hold: run id and node row id required")
	}
	if cap < 0 {
		cap = 0
	}
	if err := ensureQuotaHoldSchema(s.db); err != nil {
		return RunflowQuotaHold{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RunflowQuotaHold{}, err
	}
	defer tx.Rollback()
	existing, err := loadQuotaHoldClaim(ctx, tx, nodeRunID)
	if err == nil {
		existing.Already = true
		return existing, nil
	}
	if !errors.Is(err, ErrQuotaHoldClaimNotFound) {
		return RunflowQuotaHold{}, err
	}
	var taskID string
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT task_id, holds_used FROM runflows WHERE id=?`, runID).Scan(&taskID, &used); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RunflowQuotaHold{}, ErrRunflowNotFound
		}
		return RunflowQuotaHold{}, err
	}
	now := s.quotaHoldNow()
	hold := RunflowQuotaHold{
		RunID: runID, NodeRunID: nodeRunID, NodeID: nodeID, TaskID: taskID,
		Until: until, Used: used, Cap: cap,
	}
	if used < cap {
		res, err := tx.ExecContext(ctx, `UPDATE runflows SET holds_used = holds_used + 1 WHERE id=? AND holds_used < ?`, runID, cap)
		if err != nil {
			return RunflowQuotaHold{}, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return RunflowQuotaHold{}, err
		} else if n > 0 {
			used++
			hold.Granted = true
			hold.Used = used
		}
	}
	if !hold.Granted {
		hold.Used = cap
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO workflow_quota_hold_claims
(runflow_node_id, run_id, node_id, task_id, until, used, cap, granted, created_at)
VALUES (?,?,?,?,?,?,?,?,?)
ON CONFLICT(runflow_node_id) DO NOTHING`,
		nodeRunID, runID, nodeID, taskID, until, hold.Used, cap, boolInt(hold.Granted), formatProjectWaitTime(now))
	if err != nil {
		return RunflowQuotaHold{}, err
	}
	if err := tx.Commit(); err != nil {
		return RunflowQuotaHold{}, err
	}
	if hold.Granted {
		hold.NoticeID = quotaHoldNoticeID(nodeRunID)
	}
	return hold, nil
}

// RecoverRunflowQuotaHoldNotice 只补落缺失的配额挂起通知；通知事件号与
// noteQuotaHold 相同（按节点行号幂等），不改 holds_used。
func (s *TaskStore) RecoverRunflowQuotaHoldNotice(ctx context.Context, taskID, runflowNodeID string) (TaskEvent, bool, error) {
	taskID = strings.TrimSpace(taskID)
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	if taskID == "" || runflowNodeID == "" {
		return TaskEvent{}, false, errors.New("workflow quota hold: task id and node row id required")
	}
	if err := ensureQuotaHoldSchema(s.db); err != nil {
		return TaskEvent{}, false, err
	}
	hold, err := loadQuotaHoldClaim(ctx, s.db, runflowNodeID)
	if err != nil {
		return TaskEvent{}, false, err
	}
	if !hold.Granted {
		return TaskEvent{}, false, ErrQuotaHoldsExhausted
	}
	if hold.TaskID != "" && hold.TaskID != taskID {
		return TaskEvent{}, false, fmt.Errorf("workflow quota hold: task %s does not own node row %s", taskID, runflowNodeID)
	}
	noticeID := quotaHoldNoticeID(runflowNodeID)
	body := quotaHoldNoticeBody(hold.NodeID, hold.Until, hold.Used, hold.Cap)
	created, err := s.AddEventOnce(ctx, TaskEvent{
		ID:        noticeID,
		TaskID:    taskID,
		Type:      TaskEventQuotaHold,
		Payload:   quotaHoldNoticePayload(noticeID, body, "", ActivitySeverityInfo, ActivityClassDiagnostic),
		CreatedAt: s.quotaHoldNow(),
	})
	if err != nil {
		return TaskEvent{}, false, err
	}
	row := s.db.QueryRowContext(ctx, `
SELECT id, task_id, stage_run_id, type, payload_json, created_at
FROM task_events WHERE id=?`, noticeID)
	ev, err := scanTaskEvent(row)
	if err != nil {
		return TaskEvent{}, false, err
	}
	return ev, created, nil
}

func quotaHoldNoticePayload(id, body, decisionID, severity, class string) string {
	return eventPayload(map[string]any{
		"notice_id": id, "body": body, "decision_id": decisionID,
		"severity": severity, "class": class,
	})
}
