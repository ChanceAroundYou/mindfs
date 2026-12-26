package kanban

import (
	"context"
	"errors"
	"strings"
	"time"
)

// recoverInterruptedUserMessageDecisions 是 coordinate 专用的启动回收：只把
// 用户留言的 applying 决策标 failed。事件决策的 applying 代表「副作用可能已
// 发生、事件还没落终态」，必须留给 replayCoordinateEventDecision 重新应用，
// 否则崩溃恢复会把已经可见的回复标成失败。
func (s *RouterStore) recoverInterruptedUserMessageDecisions(ctx context.Context, reason string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("router store requires a database")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "router apply interrupted by process restart"
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE router_decisions SET status = ?, error = ?, updated_at = ?
WHERE status = ? AND trigger_kind = ? AND `+routerRootScope,
		string(RouterDecisionFailed), reason, time.Now().UTC().Format(routerTimeLayout),
		string(RouterDecisionApplying), string(RouterTriggerUserMessage), s.routingRoot, s.routingRoot)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}
