// WP-03 outbox 的**只读投影与恢复入口**。
//
// 留言的唯一写入口是 TaskStore.PostComment（continue_requests + outbox_items
// 同事务落库），投递结算的唯一实现是 workflow_comments.go 的收敛逻辑。这里
// 只保留启动恢复与诊断需要的读取路径，以及建表兼容：
//   - continue_requests: 每条留言对应的幂等执行请求（(task_id, comment_id) 唯一）
//   - node_runs:         WP-03 遗留 RunflowNode 行，只读兜底（canonical 是 workflow_node_runs）
//   - outbox_items:      留言投递的持久投影，随 continue_requests 同步更新
//
// 旧版本的 RecordComment/Consume/DrainAfterRunflowNode 与生产投递路径重叠，接线会
// 双发，已删除；不要再引入第二套写入口。

package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// EnsureOutboxTables 建/兼容三张表。幂等。
//
// continue_requests 的 canonical DDL 属于 WP-01 的 migrateComments（request_id 主键）。
// 这里必须写同一份定义：两处都 CREATE TABLE IF NOT EXISTS，谁先执行谁定表结构 ——
// 如果这里还写 id 主键，一旦它先跑，后续所有按 request_id 的查询（A1 留言、A3 队列、
// 启动恢复）都会因列不存在而失败。写成同一份就没有先后依赖。
func EnsureOutboxTables(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, schemaOutboxDDL)
	return err
}

func parseOutboxTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

// GetRequest 按 id 取 ContinueRequest（恢复与诊断用）。
func (o *OutboxService) GetRequest(ctx context.Context, id string) (ContinueRequestRecord, error) {
	var r ContinueRequestRecord
	var createdAt, updatedAt string
	err := o.Store.db.QueryRowContext(ctx,
		`SELECT request_id, task_id, comment_id, root_id, node_run_id, session_key, message, author, workflow_choice, status, prev_attempt_id, created_at, updated_at FROM continue_requests WHERE request_id=?`, id).Scan(
		&r.ID, &r.TaskID, &r.CommentID, &r.RootID, &r.RunflowNodeID, &r.SessionKey, &r.Message, &r.Author, &r.WorkflowChoice, &r.Status, &r.PrevAttemptID, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ContinueRequestRecord{}, ErrOutboxNotFound
	}
	if err != nil {
		return ContinueRequestRecord{}, err
	}
	r.CreatedAt = parseOutboxTime(createdAt)
	r.UpdatedAt = parseOutboxTime(updatedAt)
	return r, nil
}

// ListForTask 按创建时间 FIFO 列出某任务的全部 ContinueRequest。
func (o *OutboxService) ListForTask(ctx context.Context, taskID string) ([]ContinueRequestRecord, error) {
	rows, err := o.Store.db.QueryContext(ctx,
		`SELECT request_id, task_id, comment_id, root_id, node_run_id, session_key, message, author, workflow_choice, status, prev_attempt_id, created_at, updated_at FROM continue_requests WHERE task_id=? ORDER BY created_at ASC, request_id ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ContinueRequestRecord
	for rows.Next() {
		var r ContinueRequestRecord
		var createdAt, updatedAt string
		if err := rows.Scan(&r.ID, &r.TaskID, &r.CommentID, &r.RootID, &r.RunflowNodeID, &r.SessionKey, &r.Message, &r.Author, &r.WorkflowChoice, &r.Status, &r.PrevAttemptID, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		r.CreatedAt = parseOutboxTime(createdAt)
		r.UpdatedAt = parseOutboxTime(updatedAt)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListPending 返回仍在等待投递的 outbox items，按任务 + 创建时间 FIFO 排序。
// 保留 legacy 状态（steer_sent 等）是为了让升级前的旧行仍然可见。
func (o *OutboxService) ListPending(ctx context.Context, taskID string) ([]OutboxItem, error) {
	rows, err := o.Store.db.QueryContext(ctx,
		`SELECT id, task_id, request_id, node_run_id, session_key, message, status, created_at, updated_at FROM outbox_items WHERE task_id=? AND status IN ('recorded','delivery_pending','steer_sent','queued','steer_pending') ORDER BY created_at ASC, request_id ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		var createdAt, updatedAt string
		if err := rows.Scan(&it.ID, &it.TaskID, &it.RequestID, &it.RunflowNodeID, &it.SessionKey, &it.Message, &it.Status, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		it.CreatedAt = parseOutboxTime(createdAt)
		it.UpdatedAt = parseOutboxTime(updatedAt)
		out = append(out, it)
	}
	return out, rows.Err()
}

func nowUTC() time.Time { return time.Now().UTC() }
