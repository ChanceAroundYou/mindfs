package kanban

import (
	"context"
	"time"
)

// routeTaskStatusError 是路由层的状态闸门：终态任务不写。paused 已退休，
// 旧库读到即迁移，这里不再单独挡。
func routeTaskStatusError(status string) error {
	if isTerminalStatus(status) {
		return ErrTaskClosed
	}
	return nil
}

// A reply may already be visible when its result projection runs. Keep a
// completion that committed in that interval authoritative for the task card.
// paused/fail 已退休，但库里可能还有未迁移的旧行，守卫按字面值一并排除。
func (s *TaskStore) recordReplySummaryIfActive(ctx context.Context, taskID, body string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET result_summary=?, updated_at=? WHERE id=? AND status NOT IN (?,?,?,?)`,
		truncateSummary(body), s.now().UTC().Format(time.RFC3339Nano), taskID,
		StatusSuccess, StatusCancelled, "paused", "fail")
	return err
}
