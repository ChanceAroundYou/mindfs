package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ClearMessageDeferred 去掉一条留言的「先不执行」标记（RunNow 派发用）：
// 只有 queued 状态且确实带标记的留言会被改；已消费、状态不符或本来无标记
// 时返回 (false, nil)。标记清除后恢复扫描才会重新调度这条留言。
//
// 「先不执行」是新建任务勾掉「立即执行」的语义：首条留言带 deferred 标记
// 入队但不进 Router lane（见 TaskMessageInput.Defer 与 scheduleTaskMessageLocked）。
func (q *MessageQueueStore) ClearMessageDeferred(ctx context.Context, id string) (bool, error) {
	updated, err := q.claimDeferredMessage(ctx, id, nil)
	return updated != "", err
}

// claimDeferredMessage 返回本次成功写入的载荷，只有一个并发领取者能拿到它。
func (q *MessageQueueStore) claimDeferredMessage(ctx context.Context, id string, validate func(taskMessagePayload) error) (string, error) {
	exec, err := q.execer()
	if err != nil {
		return "", err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", messageQueueInvalid("message id required")
	}
	var raw string
	err = exec.QueryRowContext(ctx,
		`SELECT payload_json FROM message_queue WHERE id=? AND state=?`,
		id, string(MessageStateQueued)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("message queue: clear deferred: %w", err)
	}
	payload, err := decodeTaskMessagePayload(raw)
	if err != nil {
		return "", err
	}
	if !payload.Deferred {
		return "", nil
	}
	if validate != nil {
		if err := validate(payload); err != nil {
			return "", err
		}
	}
	payload.Deferred = false
	payload.WasDeferred = true
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("message queue: clear deferred marshal: %w", err)
	}
	res, err := exec.ExecContext(ctx,
		`UPDATE message_queue SET payload_json=? WHERE id=? AND state=? AND payload_json=?`,
		string(encoded), id, string(MessageStateQueued), raw)
	if err != nil {
		return "", fmt.Errorf("message queue: clear deferred: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("message queue: clear deferred affected: %w", err)
	}
	if affected != 1 {
		return "", nil
	}
	return string(encoded), nil
}
