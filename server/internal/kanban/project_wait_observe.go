package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ApplyObservation 在一个事务里完成：校验来源与 Run、按等待号/来源/变化版本
// 去重、推进已见游标、更新条件状态，并在未暂停且命中时结算等待、写入待投递
// 唤醒引用。已终态等待的迟到事件只返回当前状态，不复活也不改游标。
func (p *ProjectWaitStore) ApplyObservation(
	ctx context.Context,
	waitID, conditionID string,
	obs ProjectWaitObservation,
) (ProjectWait, bool, error) {
	if err := p.ensure(); err != nil {
		return ProjectWait{}, false, err
	}
	waitID = strings.TrimSpace(waitID)
	conditionID = strings.TrimSpace(conditionID)
	if waitID == "" || conditionID == "" {
		return ProjectWait{}, false, projectWaitInvalid("wait id and condition id required")
	}
	obs, err := normalizeProjectWaitObservation(obs)
	if err != nil {
		return ProjectWait{}, false, err
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: begin observation: %w", err)
	}
	defer tx.Rollback()
	wait, err := p.loadWait(ctx, tx, waitID)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectWait{}, false, fmt.Errorf("%w: %s", ErrProjectWaitNotFound, waitID)
	}
	if err != nil {
		return ProjectWait{}, false, err
	}
	if wait.Status != ProjectWaitStatusWaiting {
		return wait, false, nil
	}
	cond := findProjectWaitCondition(&wait, conditionID)
	if cond == nil {
		return ProjectWait{}, false, projectWaitInvalid("condition %q not found on wait %s", conditionID, waitID)
	}
	if err := matchProjectWaitSource(*cond, obs); err != nil {
		return wait, false, err
	}
	if cond.Status != ProjectWaitConditionPending {
		return wait, false, nil
	}
	now := p.clockNow()
	stamp := formatProjectWaitTime(now)
	res, err := tx.ExecContext(ctx, `INSERT INTO project_wait_signals
(wait_id, source_kind, source_id, change_version, condition_id, observation_status,
 run_id, reason, evidence_json, received_at)
VALUES (?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(wait_id, source_kind, source_id, change_version) DO NOTHING`,
		waitID, string(obs.SourceKind), obs.SourceID, obs.ChangeVersion, conditionID,
		string(obs.Status), obs.RunID, obs.Reason, obs.EvidenceJSON, stamp)
	if err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: record signal: %w", err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: signal rows: %w", err)
	}
	if inserted == 0 {
		return wait, false, nil
	}
	condStatus := ProjectWaitConditionPending
	condSettled := ""
	switch obs.Status {
	case ProjectWaitObservationSatisfied:
		condStatus = ProjectWaitConditionSatisfied
		condSettled = stamp
	case ProjectWaitObservationException:
		condStatus = ProjectWaitConditionException
		condSettled = stamp
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_wait_conditions
SET status = ?, seen_version = ?, reason = ?, evidence_json = ?, updated_at = ?, settled_at = ?
WHERE wait_id = ? AND condition_id = ?`,
		string(condStatus), obs.ChangeVersion, obs.Reason, obs.EvidenceJSON, stamp, condSettled,
		waitID, conditionID); err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: update condition: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_waits SET cursor = ?, updated_at = ? WHERE wait_id = ?`,
		obs.ChangeVersion, stamp, waitID); err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: update cursor: %w", err)
	}
	cond.Status = condStatus
	cond.SeenVersion = obs.ChangeVersion
	cond.Reason = obs.Reason
	cond.EvidenceJSON = obs.EvidenceJSON
	cond.UpdatedAt = now
	cond.SettledAt = parseProjectWaitTime(condSettled)
	wait.Cursor = obs.ChangeVersion
	wait.UpdatedAt = now
	if !wait.Paused {
		if _, err := p.evaluateWaitTx(ctx, tx, &wait, cond, now); err != nil {
			return ProjectWait{}, false, err
		}
	}
	updated, err := p.loadWait(ctx, tx, waitID)
	if err != nil {
		return ProjectWait{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: commit observation: %w", err)
	}
	return updated, true, nil
}

func findProjectWaitCondition(wait *ProjectWait, conditionID string) *ProjectWaitCondition {
	if wait == nil {
		return nil
	}
	for i := range wait.Conditions {
		if wait.Conditions[i].ConditionID == conditionID {
			return &wait.Conditions[i]
		}
	}
	return nil
}

func matchProjectWaitSource(cond ProjectWaitCondition, obs ProjectWaitObservation) error {
	if cond.SourceKind != obs.SourceKind || cond.SourceID != obs.SourceID {
		return fmt.Errorf("%w: condition %s observes %s/%s, got %s/%s",
			ErrProjectWaitSourceMismatch, cond.ConditionID, cond.SourceKind, cond.SourceID,
			obs.SourceKind, obs.SourceID)
	}
	if cond.RunID != "" && cond.RunID != obs.RunID {
		return fmt.Errorf("%w: condition %s expects run %q, got %q",
			ErrProjectWaitSourceMismatch, cond.ConditionID, cond.RunID, obs.RunID)
	}
	return nil
}

// evaluateWaitTx 根据当前条件状态决定是否结算。提前异常优先于任一/全部满足；
// 结算、条件取消与待投递引用写入都在调用方事务内完成。
func (p *ProjectWaitStore) evaluateWaitTx(
	ctx context.Context,
	tx *sql.Tx,
	wait *ProjectWait,
	latest *ProjectWaitCondition,
	now time.Time,
) (bool, error) {
	if wait.Status != ProjectWaitStatusWaiting {
		return false, nil
	}
	var exceptionCond, satisfiedCond *ProjectWaitCondition
	satisfiedCount, pendingCount := 0, 0
	for i := range wait.Conditions {
		c := &wait.Conditions[i]
		switch c.Status {
		case ProjectWaitConditionException:
			if exceptionCond == nil {
				exceptionCond = c
			}
		case ProjectWaitConditionSatisfied:
			satisfiedCount++
			if c == latest || satisfiedCond == nil {
				satisfiedCond = c
			}
		case ProjectWaitConditionPending:
			pendingCount++
		}
	}
	var outcome ProjectWaitStatus
	var trigger *ProjectWaitCondition
	switch {
	case exceptionCond != nil:
		outcome, trigger = ProjectWaitStatusException, exceptionCond
	case wait.Mode == ProjectWaitModeAny && satisfiedCount > 0:
		outcome, trigger = ProjectWaitStatusSatisfied, satisfiedCond
		if latest != nil && latest.Status == ProjectWaitConditionSatisfied {
			trigger = latest
		}
	case wait.Mode == ProjectWaitModeAll && satisfiedCount > 0 && pendingCount == 0:
		outcome, trigger = ProjectWaitStatusSatisfied, satisfiedCond
		if latest != nil && latest.Status == ProjectWaitConditionSatisfied {
			trigger = latest
		}
	}
	if outcome == "" || trigger == nil {
		return false, nil
	}
	stamp := formatProjectWaitTime(now)
	for i := range wait.Conditions {
		c := &wait.Conditions[i]
		if c.Status != ProjectWaitConditionPending {
			continue
		}
		c.Status = ProjectWaitConditionCancelled
		c.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE project_wait_conditions
SET status = ?, updated_at = ? WHERE wait_id = ? AND condition_id = ? AND status = ?`,
			string(ProjectWaitConditionCancelled), stamp, wait.WaitID, c.ConditionID,
			string(ProjectWaitConditionPending)); err != nil {
			return false, fmt.Errorf("project wait: cancel outstanding condition: %w", err)
		}
	}
	reason := strings.TrimSpace(trigger.Reason)
	wait.Status = outcome
	wait.TriggerSourceKind = trigger.SourceKind
	wait.TriggerSourceID = trigger.SourceID
	wait.TriggerChangeVersion = trigger.SeenVersion
	wait.TriggerReason = reason
	wait.TriggerEvidenceJSON = trigger.EvidenceJSON
	wait.UpdatedAt = now
	wait.SettledAt = now
	if _, err := tx.ExecContext(ctx, `UPDATE project_waits
SET status = ?, trigger_source_kind = ?, trigger_source_id = ?, trigger_change_version = ?,
    trigger_reason = ?, trigger_evidence_json = ?, updated_at = ?, settled_at = ?
WHERE wait_id = ? AND status = ?`,
		string(outcome), string(trigger.SourceKind), trigger.SourceID, trigger.SeenVersion,
		reason, trigger.EvidenceJSON, stamp, stamp, wait.WaitID, string(ProjectWaitStatusWaiting)); err != nil {
		return false, fmt.Errorf("project wait: settle wait: %w", err)
	}
	// Task-change 等待自身不绑定 Run；触发信号才保存被观察到的真实 Run。
	// 从持久信号读取，暂停后恢复结算也使用同一条原始证据。
	wakeRunID := wait.RunID
	if trigger.SourceKind == taskWakeSource {
		if err := tx.QueryRowContext(ctx, `SELECT run_id FROM project_wait_signals
WHERE wait_id = ? AND condition_id = ? AND source_kind = ? AND source_id = ? AND change_version = ?`,
			wait.WaitID, trigger.ConditionID, string(trigger.SourceKind), trigger.SourceID, trigger.SeenVersion,
		).Scan(&wakeRunID); err != nil {
			return false, fmt.Errorf("project wait: load task-change trigger run: %w", err)
		}
	}
	wakeupID := projectWaitWakeupID(wait.WaitID, trigger.SourceKind, trigger.SourceID, trigger.SeenVersion)
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_wait_wakeups
(wakeup_id, wait_id, root_id, project_id, session_key, task_id, owner_ref, run_id, target_json,
 source_kind, source_id, change_version, outcome, reason, status, attempts, claimed_by,
 claimed_at, due_at, last_error, created_at, updated_at, completed_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT DO NOTHING`,
		wakeupID, wait.WaitID, wait.RootID, wait.ProjectID, wait.SessionKey, wait.TaskID,
		wait.OwnerRef, wakeRunID, string(wait.Target), string(trigger.SourceKind),
		trigger.SourceID, trigger.SeenVersion, string(outcome), reason,
		string(ProjectWaitWakeupPending), 0, "", "", stamp, "", stamp, stamp, ""); err != nil {
		return false, fmt.Errorf("project wait: insert wakeup reference: %w", err)
	}
	return true, nil
}

func projectWaitWakeupID(waitID string, kind ProjectWaitSourceKind, sourceID, version string) string {
	sum := sha256.Sum256([]byte(waitID + "\x00" + string(kind) + "\x00" + sourceID + "\x00" + version))
	return "pwake_" + hex.EncodeToString(sum[:12])
}
