package kanban

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 任务与节点状态收敛（docs/plans/2026-12-19-router-led-lifecycle §3.1/3.4/§16）。
//
// 当前词表：任务 pending/running/success/cancelled；节点
// pending/running/success/fail/skipped/cancelled。退役值 paused/waiting_user/
// fail/queued（任务）与 queued/waiting_user/unknown（节点）只允许作为历史数据
// 出现在这里 —— live 写入方已被 taskStatusAllowed / workflowNodeStatusValid 挡住。
//
// 映射规则（确定性，可重复执行）：
//   - tasks.fail → cancelled：fail 是「用户或主控决定不再执行」的旧表达，归入
//     cancelled；原因保留在 last_error（原 result_summary 兜底），事件账本不动。
//   - tasks.paused / waiting_user / queued → pending：暂停与等待都是「暂时没有
//     正在推进的执行」；running 任务留给启动对账按执行事实定 running/pending。
//   - runflow_nodes.queued / waiting_user → pending：行生命周期里 queued 就是
//     「已 claim 未开始」；waiting_user 是「停在等待上」，诊断原因尽力从输出
//     推断（prompt=等待审批、question=等待回答），推不出就留空。
//   - runflow_nodes.unknown → pending + recovery_required：副作用不可证明的行
//     不再自动重放，由恢复对账按会话证据定论。
//   - runflows.node_states_json 里的退役值同步重映射为 pending，否则引擎会按
//     旧词表把节点永久挡在 ready 集之外。

// migrateTaskNodeStates 幂等：每次启动都跑，但只有还存在退役值时才写。
// 旧词表库（workflow_runs/workflow_node_runs）走独立的历史转换链，这里不做
// 双重映射；本迁移只处理现代 schema 里仍带退役值的行。
func (s *TaskStore) migrateTaskNodeStates() error {
	if s.hasLegacyRunflowSchema() {
		return nil
	}
	if err := s.migrateRetiredTaskStatuses(); err != nil {
		return err
	}
	if err := s.migrateRetiredNodeStatuses(); err != nil {
		return err
	}
	return s.remapNodeStatesProjection()
}

func (s *TaskStore) migrateRetiredTaskStatuses() error {
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	// fail → cancelled，保留原因与来源：last_error 优先，原 result_summary 兜底。
	// finished_at/completed_at 是历史时间证据，不动。
	if _, err := s.db.Exec(`UPDATE tasks
	   SET last_error = COALESCE(NULLIF(TRIM(last_error), ''), NULLIF(TRIM(result_summary), ''), '历史 fail 状态迁移为 cancelled'),
	       status = 'cancelled', updated_at = ?
	   WHERE status IN ('fail', 'failed')`, stamp); err != nil {
		return fmt.Errorf("migrate retired task status fail: %w", err)
	}
	// paused / waiting_user / queued → pending。running 不在此列：迁移时没有
	// 执行事实可判，交给启动对账按行与会话证据定 running/pending。
	if _, err := s.db.Exec(`UPDATE tasks SET status = 'pending', updated_at = ?
	   WHERE status IN ('paused', 'waiting_user', 'queued')`, stamp); err != nil {
		return fmt.Errorf("migrate retired task status paused/waiting_user/queued: %w", err)
	}
	return nil
}

func (s *TaskStore) migrateRetiredNodeStatuses() error {
	// pending_reason 列：存量库在这里补（新库同样走这条 ALTER，重复即跳过）。
	if _, err := s.db.Exec(`ALTER TABLE runflow_nodes ADD COLUMN pending_reason TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return fmt.Errorf("add runflow_nodes.pending_reason: %w", err)
	}
	// G-WSZ 的 unknown_reason 曾承载「unknown 的原因」；unknown 退役后它的值
	// 是 pending 行的诊断来源，搬过来一次。
	if _, err := s.db.Exec(`UPDATE runflow_nodes SET pending_reason = unknown_reason
	   WHERE COALESCE(unknown_reason, '') <> '' AND COALESCE(pending_reason, '') = ''`); err != nil {
		return fmt.Errorf("carry unknown_reason into pending_reason: %w", err)
	}
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	// unknown → pending + recovery_required：不可证明副作用的行停在诊断上，
	// 恢复对账按会话证据定论，绝不自动重放。
	if _, err := s.db.Exec(`UPDATE runflow_nodes
	   SET status = 'pending', pending_reason = COALESCE(NULLIF(TRIM(pending_reason), ''), 'recovery_required'), updated_at = ?
	   WHERE status = 'unknown'`, stamp); err != nil {
		return fmt.Errorf("migrate retired node status unknown: %w", err)
	}
	// queued / waiting_user → pending，等待解释能从输出推断的尽量带上。
	if _, err := s.db.Exec(`UPDATE runflow_nodes
	   SET status = 'pending',
	       pending_reason = CASE
	         WHEN COALESCE(pending_reason, '') <> '' THEN pending_reason
	         WHEN json_extract(output_json, '$.prompt') IS NOT NULL THEN 'awaiting_approval'
	         WHEN json_extract(output_json, '$.question') IS NOT NULL THEN 'awaiting_answer'
	         ELSE ''
	       END,
	       updated_at = ?
	   WHERE status IN ('queued', 'waiting_user')`, stamp); err != nil {
		return fmt.Errorf("migrate retired node status queued/waiting_user: %w", err)
	}
	return nil
}

// remapNodeStatesProjection 把 runflows.node_states_json 里的退役值重映射为
// pending。只扫仍然含退役值的行，重跑零成本。
func (s *TaskStore) remapNodeStatesProjection() error {
	rows, err := s.db.Query(`SELECT id, node_states_json FROM runflows
	   WHERE node_states_json LIKE '%"queued"%' OR node_states_json LIKE '%"waiting_user"%' OR node_states_json LIKE '%"unknown"%'`)
	if err != nil {
		return fmt.Errorf("scan node_states projections: %w", err)
	}
	type projectionFix struct {
		id     string
		states map[string]string
	}
	var fixes []projectionFix
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var states map[string]string
		if err := json.Unmarshal([]byte(raw), &states); err != nil {
			continue // 坏 JSON 不是这次迁移的责任，留给运行路径处理
		}
		changed := false
		for k, v := range states {
			switch v {
			case "queued", "waiting_user", "unknown":
				states[k] = RunflowNodePending
				changed = true
			}
		}
		if changed {
			fixes = append(fixes, projectionFix{id: id, states: states})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	for _, f := range fixes {
		out, err := json.Marshal(f.states)
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE runflows SET node_states_json = ?, updated_at = ? WHERE id = ?`, string(out), stamp, f.id); err != nil {
			return fmt.Errorf("remap node_states projection %s: %w", f.id, err)
		}
	}
	return nil
}
