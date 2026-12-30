package kanban

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"time"
)

// 任务头状态与「真的有人在跑」对齐。
//
// 历史上任务状态只由两条路径写：直连回合的 beginTurnTaskStatus（开工 running、
// 收尾还原）与 workflow driver 的 projectWorkflowTaskStatus（按 Run 投影）。凡是
// 绕过这两条入口的回合 —— 用户直接给会话发消息、回答提问卡、节点被 claim 后在
// 自己会话里干活 —— 任务头都不会跟着变成运行中，反而会停在上一轮留下的
// waiting_user，界面看起来「待处理」而会话明明在跑。
//
// 这里给出唯一判定 taskRuntimeLive 与两个动作：开工抬到 running（只从
// waiting_user/pending 抬，不碰 paused/终态/归档），收尾按同一判定回落。

// TaskHasRunningWorkflowNode 检查所有 Run 的执行占用，旧 Run 仍可能有写入。
//
// 不看 NodeStates：投影只写终态（见 router_brief_open_nodes.go），运行中的节点
// 在投影里仍是 pending/空，用它判「有没有在跑」恒为假。行状态是执行器 claim 时
// 落的，才是真相。
func (s *TaskStore) TaskHasRunningWorkflowNode(ctx context.Context, taskID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM runflow_nodes n
JOIN runflows r ON r.id = n.run_id
WHERE r.task_id = ? AND n.status = ?
LIMIT 1`,
		strings.TrimSpace(taskID), RunflowNodeRunning).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// taskRuntimeLive 是「任务此刻是否有人在跑」的唯一判定：任一绑定会话正在回话，
// 或任一 Run 有节点行在跑。excludeSessionKey 用于回合收尾：结算中的那条会话已经
// 不再算「还在跑」，否则它自己会把自己永远挡在 running。
func (s *Service) taskRuntimeLive(ctx context.Context, store *TaskStore, taskID, excludeSessionKey string) bool {
	if s == nil || store == nil || strings.TrimSpace(taskID) == "" {
		return false
	}
	keys, err := store.TaskRuntimeSessionKeys(ctx, taskID)
	if err != nil {
		// 读不到绑定关系时按「在跑」处理：宁可多留一个 running，也不要把真正
		// 在干活的会话误标成待处理（与 stale OOB 恢复的 fail-closed 同一口径）。
		log.Printf("[kanban/runtime] session keys task=%s err=%v", taskID, err)
		return true
	}
	exclude := strings.TrimSpace(excludeSessionKey)
	for _, key := range keys {
		if exclude != "" && key == exclude {
			continue
		}
		if s.sessionRunning(key) {
			return true
		}
	}
	running, err := store.TaskHasRunningWorkflowNode(ctx, taskID)
	if err != nil {
		log.Printf("[kanban/runtime] running nodes task=%s err=%v", taskID, err)
		return true
	}
	return running
}

// markTaskRuntimeRunning 把「有人开始干活」抬到 running。只从等待类状态抬，
// paused 是操作员的显式决定、终态是结论、归档卡在界面上不该再亮灯，三者都不碰。
func (s *Service) markTaskRuntimeRunning(ctx context.Context, store *TaskStore, taskID string) {
	if s == nil || store == nil {
		return
	}
	task, err := store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		log.Printf("[kanban/runtime] load task %s: %v", taskID, err)
		return
	}
	if task.ArchivedAt != "" {
		return
	}
	switch task.Status {
	case StatusPending:
	default:
		return
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
		log.Printf("[kanban/runtime] mark running task=%s: %v", task.ID, err)
		return
	}
	s.broadcastTask(ctx, store, task.ID)
}

// reconcileTaskRuntimeStatus 在回合收尾时把 running 放回 pending（待人处理）—— 只有确实
// 没人跑了才落。已停在阻塞结果上的节点不占用执行名额。
func (s *Service) reconcileTaskRuntimeStatus(ctx context.Context, store *TaskStore, taskID, excludeSessionKey string) {
	if s == nil || store == nil {
		return
	}
	task, err := store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil || task.Status != StatusRunning {
		return
	}
	open, err := taskHasOpenNodes(ctx, store, task.ID)
	if err != nil {
		log.Printf("[kanban/runtime] open nodes task=%s: %v", task.ID, err)
		return
	}
	if s.taskRuntimeLive(ctx, store, task.ID, excludeSessionKey) {
		return
	}
	if open {
		s.releaseParkedTask(ctx, store, taskID)
		return
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusPending, false); err != nil {
		log.Printf("[kanban/runtime] reconcile task=%s: %v", task.ID, err)
		return
	}
	s.broadcastTask(ctx, store, task.ID)
}

// Called after checking the bound sessions. Recheck the current Run and claims
// under the same transaction as the slot release. Never drive the graph here.
func (s *Service) releaseParkedTask(ctx context.Context, store *TaskStore, taskID string) bool {
	if !s.sessionProbeConfigured() {
		return false
	}
	changed, err := store.releaseParkedTask(ctx, taskID)
	if err != nil {
		log.Printf("[kanban/runtime] parked task=%s: %v", taskID, err)
	}
	if changed {
		if store.onExecRelease != nil {
			store.onExecRelease(ctx, store.root.ID, taskID)
		}
		s.broadcastTask(ctx, store, taskID)
	}
	return changed
}

func (store *TaskStore) releaseParkedTask(ctx context.Context, taskID string) (bool, error) {
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return false, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	id, err := runflowIDForTaskTx(ctx, tx, taskID)
	if err != nil || id == "" {
		return false, err
	}
	run, err := scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=? AND task_id=?`, id, taskID))
	if err != nil {
		return false, err
	}
	if taskStatusFromRun(run) != StatusPending || !hasSuspendedNode(run) {
		return false, nil
	}
	ready, skipped, err := EngineReadyNodes(run)
	if err != nil || len(ready)+len(skipped) != 0 {
		return false, err
	}
	nodes, err := listRunflowNodes(ctx, tx, id)
	if err != nil {
		return false, err
	}
	blocked := false
	for _, n := range nodes {
		if n.Status == RunflowNodeRunning {
			return false, nil
		}
		if n.Status == RunflowNodePending {
			if n.LoopPath != "" || !projectDependencyBlocked(n) || run.NodeStates[n.NodeID] != RunflowNodePending || !workflowNodeParked(run.NodeOutputs[n.NodeID]) {
				return false, nil
			}
			blocked = true
		}
	}
	if !blocked {
		return false, nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?, updated_at=? WHERE id=? AND status=? AND archived_at=''
 AND NOT EXISTS (SELECT 1 FROM stop_scope_external_jobs WHERE task_id=tasks.id AND resource_held<>0)
 AND NOT EXISTS (SELECT 1 FROM stop_scope_workers WHERE task_id=tasks.id AND state<>'revoked')
 AND NOT EXISTS (SELECT 1 FROM router_task_state WHERE task_id=tasks.id AND out_of_band=1)`, StatusPending, store.now().UTC().Format(time.RFC3339Nano), taskID, StatusRunning)
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
