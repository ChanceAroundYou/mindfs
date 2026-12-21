package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// RunflowNodeRecord 是 node_runs / runflow_nodes 行的内存形态。
type RunflowNodeRecord struct {
	ID         string
	TaskID     string
	RootID     string
	SessionKey string
	Status     string
	Attempt    int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// RunflowNodeSource 说明一条 RunflowNode 身份由哪张表承载。
//
// canonical 是 runflow_nodes（(run_id,node_id,loop_path,iteration) 唯一键 +
// id 主键，承载 Workflow Runtime 的执行身份）；legacy 是 WP-03 的 node_runs
// 影子行（只有 task 级 session 绑定，没有 run/node 归属）。两者都必须可读：
// 旧留言/恢复数据不能被新运行时丢掉。
type RunflowNodeSource string

const (
	RunflowNodeSourceWorkflow RunflowNodeSource = "workflow"
	RunflowNodeSourceLegacy   RunflowNodeSource = "legacy"
)

// ResolveRunflowNode 按「canonical 优先、legacy 兜底」解析 RunflowNode 身份。
// 新运行时只应写 runflow_nodes；legacy 行保持只读兼容。
func ResolveRunflowNode(ctx context.Context, store *TaskStore, runflowNodeID string) (RunflowNodeRecord, RunflowNodeSource, error) {
	if store == nil {
		return RunflowNodeRecord{}, "", errors.New("task store required")
	}
	id := strings.TrimSpace(runflowNodeID)
	if id == "" {
		return RunflowNodeRecord{}, "", ErrRunflowNodeNotFound
	}
	if rec, found, err := resolveRunflowNode(ctx, store, id); err != nil {
		return RunflowNodeRecord{}, "", err
	} else if found {
		return rec, RunflowNodeSourceWorkflow, nil
	}
	rec, err := getLegacyRunflowNode(ctx, store, id)
	if err != nil {
		return RunflowNodeRecord{}, "", err
	}
	return rec, RunflowNodeSourceLegacy, nil
}

func resolveRunflowNode(ctx context.Context, store *TaskStore, id string) (RunflowNodeRecord, bool, error) {
	var rec RunflowNodeRecord
	var createdAt, updatedAt string
	err := store.db.QueryRowContext(ctx, `
SELECT n.id, r.task_id, COALESCE(t.root_id,''), n.session_key, n.status, n.created_at, n.updated_at
FROM runflow_nodes n
JOIN runflows r ON r.id = n.run_id
LEFT JOIN tasks t ON t.id = r.task_id
WHERE n.id=?`, id).Scan(
		&rec.ID, &rec.TaskID, &rec.RootID, &rec.SessionKey, &rec.Status, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RunflowNodeRecord{}, false, nil
	}
	if err != nil {
		return RunflowNodeRecord{}, false, err
	}
	rec.CreatedAt = parseDBTime(createdAt)
	rec.UpdatedAt = parseDBTime(updatedAt)
	return rec, true, nil
}

func getLegacyRunflowNode(ctx context.Context, store *TaskStore, id string) (RunflowNodeRecord, error) {
	var rec RunflowNodeRecord
	var createdAt, updatedAt string
	err := store.db.QueryRowContext(ctx,
		`SELECT id, task_id, root_id, session_key, status, attempt, created_at, updated_at FROM node_runs WHERE id=?`, id).Scan(
		&rec.ID, &rec.TaskID, &rec.RootID, &rec.SessionKey, &rec.Status, &rec.Attempt, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RunflowNodeRecord{}, ErrRunflowNodeNotFound
	}
	if err != nil {
		return RunflowNodeRecord{}, err
	}
	rec.CreatedAt = parseDBTime(createdAt)
	rec.UpdatedAt = parseDBTime(updatedAt)
	return rec, nil
}
