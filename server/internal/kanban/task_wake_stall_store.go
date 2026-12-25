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
	"sync"
	"time"
)

// Project Router 4b 停滞提醒的持久账本。键包含任务、Run、尝试、异常种类、
// 异常阶段与首次观察到的时间锚点；重启后沿用同一行，不重放已送达通知。
const taskWakeStallSchema = `
CREATE TABLE IF NOT EXISTS task_wake_stall_events (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  attempt_key TEXT NOT NULL,
  anomaly_kind TEXT NOT NULL,
  episode_key TEXT NOT NULL,
  phase TEXT NOT NULL CHECK (phase IN ('notice','escalated')),
  version TEXT NOT NULL,
  reason TEXT NOT NULL,
  first_seen_at TEXT NOT NULL,
  delivered_at TEXT NOT NULL DEFAULT '',
  last_handling_at TEXT NOT NULL DEFAULT '',
  pending_intervention INTEGER NOT NULL DEFAULT 0,
  resolved_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id, run_id, attempt_key, anomaly_kind, episode_key, phase)
);
CREATE INDEX IF NOT EXISTS idx_task_wake_stall_pending
  ON task_wake_stall_events(root_id, task_id, pending_intervention, resolved_at);
CREATE INDEX IF NOT EXISTS idx_task_wake_stall_version
  ON task_wake_stall_events(root_id, version, phase);
CREATE TABLE IF NOT EXISTS task_wake_stall_tools (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  attempt_key TEXT NOT NULL,
  tool_sig TEXT NOT NULL DEFAULT '',
  progress_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id, attempt_key)
);
`

var (
	taskWakeStallMigrateMu sync.Mutex
	taskWakeStallMigrated  = map[*sql.DB]struct{}{}
)

func ensureTaskWakeStallSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("task wake stall: database unavailable")
	}
	taskWakeStallMigrateMu.Lock()
	_, done := taskWakeStallMigrated[db]
	taskWakeStallMigrateMu.Unlock()
	if done {
		return nil
	}
	if _, err := db.Exec(taskWakeStallSchema); err != nil {
		return fmt.Errorf("task wake stall: ensure schema: %w", err)
	}
	taskWakeStallMigrateMu.Lock()
	taskWakeStallMigrated[db] = struct{}{}
	taskWakeStallMigrateMu.Unlock()
	return nil
}

type taskWakeStallState struct {
	Version, Reason, Attempt, Anchor string
	FirstSeen, DeliveredAt           string
	LastHandlingAt                   string
	Pending                          bool
}

type taskWakeStallDetection struct {
	RootID, TaskID, RunID             string
	AttemptKey, Kind, Episode, Anchor string
	StartAt, Now                      time.Time
}

func taskWakeStallVersion(root, task, run, attempt, kind, episode, phase string) string {
	raw := strings.Join([]string{root, task, run, attempt, kind, episode, phase}, "\x00")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
}

func (store *TaskStore) taskWakeStallUpsertPhase(ctx context.Context, d taskWakeStallDetection, reason, phase, version string) (taskWakeStallState, error) {
	if err := ensureTaskWakeStallSchema(store.db); err != nil {
		return taskWakeStallState{}, err
	}
	stamp := formatProjectWaitTime(d.Now)
	_, err := store.db.ExecContext(ctx, `INSERT INTO task_wake_stall_events
(root_id,task_id,run_id,attempt_key,anomaly_kind,episode_key,phase,version,reason,first_seen_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(root_id,task_id,run_id,attempt_key,anomaly_kind,episode_key,phase) DO NOTHING`,
		d.RootID, d.TaskID, d.RunID, d.AttemptKey, d.Kind, d.Episode, phase, version, reason, stamp, stamp)
	if err != nil {
		return taskWakeStallState{}, fmt.Errorf("task wake stall: upsert phase: %w", err)
	}
	return store.taskWakeStallLoadPhase(ctx, d, phase)
}

func (store *TaskStore) taskWakeStallLoadPhase(ctx context.Context, d taskWakeStallDetection, phase string) (taskWakeStallState, error) {
	var st taskWakeStallState
	var pending int
	err := store.db.QueryRowContext(ctx, `SELECT version,reason,attempt_key,episode_key,first_seen_at,delivered_at,last_handling_at,pending_intervention
FROM task_wake_stall_events
WHERE root_id=? AND task_id=? AND run_id=? AND attempt_key=? AND anomaly_kind=? AND episode_key=? AND phase=?`,
		d.RootID, d.TaskID, d.RunID, d.AttemptKey, d.Kind, d.Episode, phase).
		Scan(&st.Version, &st.Reason, &st.Attempt, &st.Anchor, &st.FirstSeen, &st.DeliveredAt, &st.LastHandlingAt, &pending)
	if err != nil {
		return taskWakeStallState{}, fmt.Errorf("task wake stall: load phase: %w", err)
	}
	st.Pending = pending != 0
	return st, nil
}

func (store *TaskStore) taskWakeStallClearPending(ctx context.Context, root, taskID string, keep *taskWakeStallDetection, now time.Time) error {
	if err := ensureTaskWakeStallSchema(store.db); err != nil {
		return err
	}
	stamp := formatProjectWaitTime(now)
	if keep == nil {
		_, err := store.db.ExecContext(ctx, `UPDATE task_wake_stall_events
SET pending_intervention=0,resolved_at=CASE WHEN resolved_at='' THEN ? ELSE resolved_at END,updated_at=?
WHERE root_id=? AND task_id=? AND pending_intervention=1 AND resolved_at=''`, stamp, stamp, root, taskID)
		return err
	}
	_, err := store.db.ExecContext(ctx, `UPDATE task_wake_stall_events
SET pending_intervention=0,resolved_at=CASE WHEN resolved_at='' THEN ? ELSE resolved_at END,updated_at=?
WHERE root_id=? AND task_id=? AND pending_intervention=1 AND resolved_at=''
AND NOT (run_id=? AND attempt_key=? AND anomaly_kind=? AND episode_key=?)`,
		stamp, stamp, root, taskID, keep.RunID, keep.AttemptKey, keep.Kind, keep.Episode)
	return err
}

func (store *TaskStore) taskWakeStallRecordHandling(ctx context.Context, d taskWakeStallDetection, phase string, at time.Time) error {
	if at.IsZero() {
		return nil
	}
	if err := ensureTaskWakeStallSchema(store.db); err != nil {
		return err
	}
	stamp := formatProjectWaitTime(at)
	_, err := store.db.ExecContext(ctx, `UPDATE task_wake_stall_events
SET last_handling_at=?,updated_at=?
WHERE root_id=? AND task_id=? AND run_id=? AND attempt_key=? AND anomaly_kind=? AND episode_key=? AND phase=?
AND (last_handling_at='' OR last_handling_at<?)`,
		stamp, formatProjectWaitTime(d.Now), d.RootID, d.TaskID, d.RunID, d.AttemptKey, d.Kind, d.Episode, phase, stamp)
	return err
}

func (store *TaskStore) taskWakeStallDelivered(ctx context.Context, tx *sql.Tx, event TaskWakeEvent, now time.Time) error {
	if event.Phase == "" {
		return nil
	}
	stamp := formatProjectWaitTime(now)
	pending := 0
	if event.Phase == taskWakeStallPhaseEscalated {
		pending = 1
	}
	_, err := tx.ExecContext(ctx, `UPDATE task_wake_stall_events
SET delivered_at=CASE WHEN delivered_at='' THEN ? ELSE delivered_at END,
 pending_intervention=CASE WHEN ?=1 AND resolved_at='' THEN 1 ELSE pending_intervention END,
 resolved_at=CASE WHEN ?=1 THEN '' ELSE resolved_at END,
 updated_at=?
WHERE root_id=? AND version=? AND phase=? AND delivered_at=''`,
		stamp, pending, pending, stamp, event.RootID, event.Version, event.Phase)
	if err != nil {
		return fmt.Errorf("task wake stall: mark delivered: %w", err)
	}
	if event.Phase != taskWakeStallPhaseEscalated {
		return nil
	}
	noteID := "task-wake-stall-escalated:" + event.Version
	body := fmt.Sprintf("任务 #%d 停滞升级待负责人介入：task=%s run=%s reason=%s time=%s。请核实当前执行者；系统未自动取消、重派或打断。",
		event.Number, event.TaskID, event.RunID, event.Reason, event.At)
	payload, err := json.Marshal(map[string]any{
		"notice_id": noteID, "body": body, "severity": ActivitySeverityWarning,
		"class": ActivityClassNeedsYou, "phase": taskWakeStallPhaseEscalated,
		"task_id": event.TaskID, "run_id": event.RunID, "reason": event.Reason, "time": event.At,
	})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO task_events(id,task_id,stage_run_id,type,payload_json,created_at)
VALUES(?,?,'',?,?,?)`, noteID, event.TaskID, TaskEventRouterNote, string(payload), stamp)
	if err != nil {
		return fmt.Errorf("task wake stall: visible note: %w", err)
	}
	return nil
}

type taskWakeStallObservation struct {
	Disconnected   bool
	CheckpointAt   time.Time
	PIDComputation bool
}

func (store *TaskStore) taskWakeStallObserve(ctx context.Context, rootID, taskID, runID, session string, start time.Time) (taskWakeStallObservation, error) {
	var out taskWakeStallObservation
	if err := store.ProjectObserve().ensure(); err != nil {
		return out, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT source_id,signal,evidence_json,observed_at
FROM project_observe_evidence WHERE root_id=? AND observed_at>=? ORDER BY observed_at ASC`,
		rootID, formatProjectWaitTime(start))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var latestAt time.Time
	for rows.Next() {
		var sourceID, signal, raw, observed string
		if err := rows.Scan(&sourceID, &signal, &raw, &observed); err != nil {
			return out, err
		}
		// 持久观察摘要将 heartbeat_ttl 写为字符串，不能按输入 DTO 的
		// time.Duration 解码。这里只取判定需要的字段。
		var ev struct {
			RunID             string             `json:"run_id"`
			Kind              ProjectObserveKind `json:"kind"`
			PID               int                `json:"pid"`
			Checkpoint        string             `json:"checkpoint"`
			ObserverConnected *bool              `json:"observer_connected"`
			ObserverError     string             `json:"observer_error"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		at := parseProjectWaitTime(observed)
		if at.Before(start) {
			continue
		}
		relevant := ev.RunID == runID && runID != ""
		if ev.RunID == "" {
			relevant = sourceID == taskID || sourceID == runID || (session != "" && sourceID == session)
		}
		if !relevant {
			continue
		}
		kind := ev.Kind
		if kind == "" {
			kind = ProjectObserveKind(signal)
		}
		if signal == "checkpoint" || kind == ProjectObserveCheckpoint || strings.TrimSpace(ev.Checkpoint) != "" {
			if at.After(out.CheckpointAt) {
				out.CheckpointAt = at
			}
		}
		if !at.Before(latestAt) {
			latestAt = at
			out.Disconnected = signal == string(ProjectObserveSignalObserverDisconnected) ||
				signal == string(ProjectObserveSignalObserverFailure) ||
				(ev.ObserverConnected != nil && !*ev.ObserverConnected) || strings.TrimSpace(ev.ObserverError) != ""
			out.PIDComputation = signal == string(ProjectObserveSignalPending) && ev.PID > 0
		}
	}
	return out, rows.Err()
}

func (store *TaskStore) taskWakeStallNodeOutput(ctx context.Context, nodeRowID string) (time.Time, error) {
	var stamp string
	err := store.db.QueryRowContext(ctx, `SELECT COALESCE(last_output_at,'') FROM runflow_nodes WHERE id=?`, nodeRowID).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if strings.TrimSpace(stamp) == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, nil
	}
	return at.UTC(), nil
}

func taskWakeToolSignature(calls []RouterToolCallBlock) (string, bool) {
	running := false
	items := make([]string, 0, len(calls))
	for _, c := range calls {
		if c.Status == "running" {
			running = true
			items = append(items, "running:"+c.TurnID+":"+c.CallID)
			continue
		}
		// 读、搜索、目录浏览及其新调用编号只能证明有活动。
		// 通用执行工具没有结构化结果时不能把重复 shell 读取算成交付。
		if c.Status != "complete" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(c.Kind)) {
		case "edit", "write", "delete", "move", "create":
		default:
			continue
		}
		body := sha256.Sum256([]byte(c.Body))
		parts := []string{c.TurnID, c.CallID, c.Status, c.Kind, c.Title, strings.Join(c.Paths, ","), fmt.Sprintf("%x", body)}
		items = append(items, strings.Join(parts, "\x00"))
	}
	sort.Strings(items)
	raw := sha256.Sum256([]byte(strings.Join(items, "\x01")))
	return fmt.Sprintf("%x", raw), running
}

func (store *TaskStore) taskWakeStallTools(ctx context.Context, rootID, taskID, attemptKey string, calls []RouterToolCallBlock, start, now time.Time) (time.Time, bool, error) {
	sig, running := taskWakeToolSignature(calls)
	if err := ensureTaskWakeStallSchema(store.db); err != nil {
		return time.Time{}, running, err
	}
	var storedSig, progress string
	err := store.db.QueryRowContext(ctx, `SELECT tool_sig,progress_at FROM task_wake_stall_tools
WHERE root_id=? AND task_id=? AND attempt_key=?`, rootID, taskID, attemptKey).Scan(&storedSig, &progress)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = store.db.ExecContext(ctx, `INSERT INTO task_wake_stall_tools(root_id,task_id,attempt_key,tool_sig,progress_at,updated_at)
VALUES(?,?,?,?,?,?) ON CONFLICT(root_id,task_id,attempt_key) DO NOTHING`, rootID, taskID, attemptKey, sig, formatProjectWaitTime(start), formatProjectWaitTime(now))
		return time.Time{}, running, err
	}
	if err != nil {
		return time.Time{}, running, err
	}
	if storedSig != sig {
		_, err = store.db.ExecContext(ctx, `UPDATE task_wake_stall_tools SET tool_sig=?,progress_at=?,updated_at=?
WHERE root_id=? AND task_id=? AND attempt_key=?`, sig, formatProjectWaitTime(now), formatProjectWaitTime(now), rootID, taskID, attemptKey)
		return now, running, err
	}
	return parseProjectWaitTime(progress), running, nil
}

func (store *TaskStore) taskWakeStallExempt(ctx context.Context, rootID, taskID, runID string, node RunflowNode) (bool, error) {
	var active int
	err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_asks
WHERE task_id=? AND (root_id=? OR root_id='') AND (runflow_id='' OR runflow_id=?)
AND status IN ('pending','answering','delivered','approved','executing','execution_unknown')`, taskID, rootID, runID).Scan(&active)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return true, nil
	}
	if err := store.ProjectWait().ensure(); err != nil {
		return false, err
	}
	err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_waits w
WHERE w.root_id=? AND w.status='waiting' AND w.paused=0
AND (w.task_id=? OR (w.run_id<>'' AND w.run_id=?) OR (w.task_id='' AND w.session_key=?))
AND w.owner_ref NOT LIKE 'task-wake:%'
AND NOT EXISTS (SELECT 1 FROM project_wait_conditions c WHERE c.wait_id=w.wait_id AND c.source_kind='task_change')`,
		rootID, taskID, runID, node.SessionKey).Scan(&active)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return true, nil
	}
	if runID != "" && node.ID != "" {
		var lastHuman string
		err = store.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT type FROM runflow_events
WHERE run_id=? AND (node_run_id=? OR node_id=?)
AND type IN ('human_waiting','human_approved','human_rejected') ORDER BY seq DESC LIMIT 1),'')`,
			runID, node.ID, node.NodeID).Scan(&lastHuman)
		if err != nil {
			return false, err
		}
		if lastHuman == WorkflowEventHumanWaiting {
			return true, nil
		}
	}
	return false, nil
}

func (store *TaskStore) taskWakeStallDeliveryAt(ctx context.Context, rootID, taskID string, start time.Time) (time.Time, error) {
	var stamp string
	err := store.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(delivered_at),'') FROM project_delivery_outbox
WHERE root_id=? AND task_id=? AND state='delivered' AND delivered_at<>''`, rootID, taskID).Scan(&stamp)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	if stamp == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || !at.After(start) {
		return time.Time{}, nil
	}
	return at.UTC(), nil
}
