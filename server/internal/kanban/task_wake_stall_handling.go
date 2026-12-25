package kanban

import (
	"context"
	"strings"
	"time"
)

// taskWakeStallHandling 汇总首次通知送达后的处理证据。送达本身不算处理；
// 只有新的/仍在进行的决定、审批、排队留言、等待、直接介入或后续投递才推迟升级。
func (store *TaskStore) taskWakeStallHandling(ctx context.Context, rootID, taskID, runID, session string, since time.Time) (bool, time.Time, error) {
	var active bool
	var latest time.Time
	note := func(at time.Time, isActive bool) {
		if at.After(latest) {
			latest = at
		}
		if isActive {
			active = true
		}
	}
	activeAsk := `SELECT COUNT(*) FROM pending_asks
WHERE task_id=? AND (root_id=? OR root_id='') AND (runflow_id='' OR runflow_id=?)
AND status IN ('pending','answering','delivered','approved','executing','execution_unknown')`
	var n int
	if err := store.db.QueryRowContext(ctx, activeAsk, taskID, rootID, runID).Scan(&n); err != nil {
		return false, time.Time{}, err
	}
	if n > 0 {
		var stamp string
		if err := store.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(updated_at),'') FROM pending_asks
WHERE task_id=? AND (root_id=? OR root_id='') AND (runflow_id='' OR runflow_id=?)
AND status IN ('pending','answering','delivered','approved','executing','execution_unknown')`,
			taskID, rootID, runID).Scan(&stamp); err != nil {
			return false, time.Time{}, err
		}
		note(parseProjectWaitTime(stamp), true)
	}
	rows, err := store.db.QueryContext(ctx, `SELECT status,created_at,updated_at FROM router_decisions
 WHERE root_id=? AND task_id=? AND status IN (?,?)
 AND (trigger_kind<>? OR EXISTS (
 SELECT 1 FROM json_each(CASE WHEN json_valid(actions_json) THEN actions_json ELSE '[]' END)
 WHERE json_extract(value,'$.kind')<>?))`, rootID, taskID, RouterDecisionApplying, RouterDecisionApplied, RouterTriggerTurnHeartbeat, RouterActionSilent)
	if err != nil {
		return false, time.Time{}, err
	}
	for rows.Next() {
		var state, created, updated string
		if err := rows.Scan(&state, &created, &updated); err != nil {
			rows.Close()
			return false, time.Time{}, err
		}
		activeDecision := state == string(RouterDecisionApplying)
		note(parseProjectWaitTime(created), activeDecision)
		note(parseProjectWaitTime(updated), activeDecision)
	}
	if err := rows.Close(); err != nil {
		return false, time.Time{}, err
	}
	var stamp string
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM message_queue WHERE root_id=? AND task_id=? AND state IN ('queued','pending_phase','needs_user','unknown')`, rootID, taskID).Scan(&n); err != nil {
		return false, time.Time{}, err
	}
	if n > 0 {
		if err := store.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM message_queue WHERE root_id=? AND task_id=? AND state IN ('queued','pending_phase','needs_user','unknown')`, rootID, taskID).Scan(&stamp); err != nil {
			return false, time.Time{}, err
		}
		note(parseProjectWaitTime(stamp), true)
	}
	if err := store.ProjectWait().ensure(); err != nil {
		return false, time.Time{}, err
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(updated_at),'') FROM project_waits w
WHERE w.root_id=? AND w.status='waiting' AND w.paused=0
AND (w.task_id=? OR (w.run_id<>'' AND w.run_id=?) OR (w.task_id='' AND w.session_key=?))
AND w.owner_ref NOT LIKE 'task-wake:%'
AND NOT EXISTS (SELECT 1 FROM project_wait_conditions c WHERE c.wait_id=w.wait_id AND c.source_kind='task_change')`,
		rootID, taskID, runID, session).Scan(&stamp); err != nil {
		return false, time.Time{}, err
	}
	if stamp != "" {
		note(parseProjectWaitTime(stamp), true)
	}
	stamp = ""
	err = store.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(updated_at),'') FROM project_direct_interventions
WHERE root_id=? AND task_id=? AND state IN ('pending','observed')`, rootID, taskID).Scan(&stamp)
	if err != nil && !strings.Contains(err.Error(), "no such table") {
		return false, time.Time{}, err
	}
	if stamp != "" {
		note(parseProjectWaitTime(stamp), true)
	}
	var pendingOutbox int
	var pendingStamp, deliveredStamp string
	err = store.db.QueryRowContext(ctx, `SELECT
 COALESCE(MAX(CASE WHEN state IN ('pending','unknown') THEN 1 ELSE 0 END),0),
 COALESCE(MAX(CASE WHEN state IN ('pending','unknown') THEN updated_at ELSE '' END),''),
 COALESCE(MAX(CASE WHEN state='delivered' AND delivered_at>=? THEN delivered_at ELSE '' END),'')
FROM project_delivery_outbox WHERE root_id=? AND task_id=?`, formatProjectWaitTime(since), rootID, taskID).Scan(&pendingOutbox, &pendingStamp, &deliveredStamp)
	if err != nil && !strings.Contains(err.Error(), "no such table") {
		return false, time.Time{}, err
	}
	if pendingOutbox > 0 {
		note(parseProjectWaitTime(pendingStamp), true)
	}
	if deliveredStamp != "" {
		note(parseProjectWaitTime(deliveredStamp), false)
	}
	if runID != "" {
		var lastHuman string
		if err := store.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT type FROM runflow_events WHERE run_id=?
AND type IN ('human_waiting','human_approved','human_rejected') ORDER BY seq DESC LIMIT 1),'')`, runID).Scan(&lastHuman); err != nil {
			return false, time.Time{}, err
		}
		if lastHuman == WorkflowEventHumanWaiting {
			active = true
		}
	}
	return active, latest, nil
}
