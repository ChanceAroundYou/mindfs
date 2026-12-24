package kanban

import (
	"context"
	"database/sql"
	"fmt"
)

// consumeInstructionMessageTx 在决策落库的同一事务里消费对应的
// message_queue 行：lane 入队不是持久承诺，决策落库即所有权转移。
//
// 两条键路：旧运行时的留言以 Activity 行为真值，按 comment:<activityID>
// 幂等键消费；新运行时的留言真值就在 message_queue，按消息 ID 消费
// （UserActivityID 留空，TurnID=msg:<id> 与载荷 ID 对齐）。
func consumeInstructionMessageTx(ctx context.Context, tx *sql.Tx, decision *RouterDecision) error {
	if decision == nil || decision.TriggerKind != RouterTriggerUserMessage {
		return nil
	}
	switch {
	case decision.UserActivityID != "" && decision.TurnID == "msg:"+decision.UserActivityID:
		if _, err := tx.ExecContext(ctx, `DELETE FROM message_queue WHERE task_id=? AND root_id=? AND target_kind=? AND idempotency_key=? AND binding_version=0 AND target_session_key=''`, decision.TaskID, decision.RootID, MessageTargetRouter, "comment:"+decision.UserActivityID); err != nil {
			return fmt.Errorf("confirm router instruction: %w", err)
		}
	case decision.UserMessage != nil && decision.TurnID == "msg:"+decision.UserMessage.ID:
		for _, id := range append(decision.UserMessage.recoveredIDs, decision.UserMessage.ID) {
			res, err := tx.ExecContext(ctx, `DELETE FROM message_queue WHERE task_id=? AND root_id=? AND target_kind=? AND id=? AND binding_version=0 AND target_session_key=''`, decision.TaskID, decision.RootID, MessageTargetRouter, id)
			if err != nil {
				return fmt.Errorf("confirm router instruction: %w", err)
			}
			// 快照后任一留言被撤回时，整批回滚，等待下次扫描重新判读。
			if len(decision.UserMessage.recoveredIDs) > 0 {
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					return ErrCommentConflict
				}
			}
		}
	}
	return nil
}
