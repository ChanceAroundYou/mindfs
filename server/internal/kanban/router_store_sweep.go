package kanban

import (
	"context"
	"errors"
	"strings"
	"time"
)

// SweepStaleInterruptedDecisions 回收「停留太久、已经不可能被推进」的 applying 决策。
//
// 触发场景是进程重启：apply 进行到一半时宿主被杀，内存里的推进逻辑消失，而
// 决策行留在 applying。分两类处理，判据是**有没有可能重复执行副作用**：
//
//   - 无动作、游标未推进、无会话键：模型回合根本没跑完，删掉即可（与
//     DeleteInterruptedDecision 同一前提）。删前先清 activity 的
//     router_decision_id，不留悬空引用。
//   - 有动作：不删，避免丢掉已生成的内容；只有同 turn 没有任何 pending/claimed
//     事件（replay 永远不会来）时才标 failed，让界面不再显示「应用中断」。
//
// 同 turn 还有 pending/claimed 事件的行原样留给 replay —— 那条路径会重新应用
// 动作，提前判死反而会丢掉一次真实推进。
func (s *RouterStore) SweepStaleInterruptedDecisions(ctx context.Context, olderThan time.Duration, reason string) (deleted, failed int64, err error) {
	if olderThan <= 0 {
		olderThan = 5 * time.Minute
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "interrupted: no replayable event"
	}
	cutoff := time.Now().UTC().Add(-olderThan).Format(routerTimeLayout)
	rows, err := s.db.QueryContext(ctx, `
SELECT id, task_id, turn_id, actions_json, applied_seq, router_session_key
FROM router_decisions
WHERE status = ? AND updated_at < ? AND `+routerRootScope+`
ORDER BY updated_at ASC`,
		string(RouterDecisionApplying), cutoff, s.routingRoot, s.routingRoot)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	type staleDecision struct {
		id, taskID, turnID, actionsJSON, sessionKey string
		appliedSeq                                  int
	}
	var stale []staleDecision
	for rows.Next() {
		var d staleDecision
		if err := rows.Scan(&d.id, &d.taskID, &d.turnID, &d.actionsJSON, &d.appliedSeq, &d.sessionKey); err != nil {
			return 0, 0, err
		}
		stale = append(stale, d)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, d := range stale {
		sideEffectFree := d.appliedSeq == 0 && strings.TrimSpace(d.sessionKey) == "" &&
			isEmptyRouterActionsJSON(d.actionsJSON)
		if sideEffectFree {
			ok, err := s.deleteDecisionClearingActivities(ctx, d.id)
			if err != nil {
				return deleted, failed, err
			}
			if ok {
				deleted++
			}
			continue
		}
		replayable, err := s.hasReplayableEvent(ctx, d.taskID, d.turnID)
		if err != nil {
			return deleted, failed, err
		}
		if replayable {
			continue
		}
		if err := s.MarkDecisionStatus(ctx, d.id, RouterDecisionFailed, reason); err != nil &&
			!errors.Is(err, ErrRouterDecisionNotFound) {
			return deleted, failed, err
		}
		failed++
	}
	return deleted, failed, nil
}

func isEmptyRouterActionsJSON(raw string) bool {
	switch strings.TrimSpace(raw) {
	case "", "null", "[]":
		return true
	}
	return false
}

// hasReplayableEvent 判断这个 turn 是否还有事件会被 replay 重新应用。
//
// 只看 pending/claimed：done/failed/skipped 的事件不会再碰这行决策。turn_id 为
// 空时不可能有事件认领它，直接返回 false。
func (s *RouterStore) hasReplayableEvent(ctx context.Context, taskID, turnID string) (bool, error) {
	taskID = strings.TrimSpace(taskID)
	turnID = strings.TrimSpace(turnID)
	if taskID == "" || turnID == "" {
		return false, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM router_events
WHERE task_id = ? AND turn_id = ? AND status IN (?, ?)`,
		taskID, turnID, RouterEventPending, RouterEventClaimed).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// deleteDecisionClearingActivities 在同一事务里清引用再删决策，避免中途失败留下
// 指向不存在决策的 activity。复用 DeleteInterruptedDecision 的三条前提做最后一道
// 闸门（查询与删除之间决策可能已被推进）。
func (s *RouterStore) deleteDecisionClearingActivities(ctx context.Context, id string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
UPDATE task_activities SET router_decision_id = '' WHERE router_decision_id = ?`,
		id); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `
DELETE FROM router_decisions
WHERE id = ? AND status = ? AND applied_seq = 0
  AND actions_json IN ('[]', '', 'null') AND router_session_key = ''`,
		id, string(RouterDecisionApplying))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	return true, tx.Commit()
}
