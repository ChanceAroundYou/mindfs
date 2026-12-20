package kanban

import (
	"context"
	"time"
)

// RestoreNoRunCancelledNodeStates 把「没有 RunflowNode 行」却停在 cancelled 的节点状态
// 还原成 pending。
//
// 取消一轮 Run 会把每个节点的 NodeState 置成 cancelled，但 notify / 无执行节点的
// 状态没有对应 run 行；resume 只为有 run 行的节点重开 attempt，这类状态就一直留在
// cancelled。投影只要看到任一 cancelled 就判整个任务 cancelled（ProjectStatusFromRun），
// 于是每次有节点收尾，任务都被静默重新取消，driver 退出，排队节点永不派发。
//
// skip 是已经有 run 行、由调用方另行重开 attempt 的节点，这里不碰。
func (s *TaskStore) RestoreNoRunCancelledNodeStates(ctx context.Context, run *Runflow, skip map[string]bool, reason string) (bool, error) {
	if s == nil || s.db == nil || run == nil {
		return false, nil
	}
	states := map[string]string{}
	changed := false
	for _, n := range run.Graph.Nodes {
		st := run.NodeStates[n.ID]
		if skip[n.ID] || st != RunflowNodeCancelled {
			states[n.ID] = st
			continue
		}
		states[n.ID] = RunflowNodePending
		changed = true
	}
	if !changed {
		return false, nil
	}
	statesJSON, err := marshalWorkflowJSON(states)
	if err != nil {
		return false, err
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE workflow_runs SET node_states_json=?, revision=revision+1, updated_at=? WHERE id=? AND revision=?`,
		statesJSON, stamp, run.ID, run.Revision)
	if err != nil {
		return false, err
	}
	moved, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if moved != 1 {
		return false, ErrRunConflict
	}
	run.NodeStates = states
	run.Revision++
	return true, nil
}
