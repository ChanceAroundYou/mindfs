package kanban

import (
	"context"
	"fmt"
	"time"
)

// 只接 RunPreparedWorkflowNode 同步返回的原始结果。巡检和会话通知都不能构造结果。
// 启动对账若先停住同一执行，在原 driver 内接回，沿用正常的审批、合并和投影路径。
func (s *Service) finishOriginalWorkflowResult(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, n RunflowNode, result WorkflowNodeResult) (RunflowNode, error) {
	if result.SessionKey != n.SessionKey {
		return n, fmt.Errorf("workflow result session mismatch for %s", n.ID)
	}
	fresh, err := store.RunflowNodeByID(ctx, n.ID)
	if err != nil {
		return n, err
	}
	if fresh.RunID != run.ID || fresh.NodeID != node.ID || fresh.ExecutionGen != n.ExecutionGen ||
		fresh.BindingVersion != n.BindingVersion || fresh.SessionKey != n.SessionKey {
		return n, ErrRunConflict
	}
	if fresh.Status == RunflowNodeRunning && fresh.Output["startup_interrupted"] == true {
		// 并发回调已取得收尾权。
		return n, ErrRunConflict
	}
	if fresh.Status == RunflowNodePending && fresh.PendingReason == RunflowNodePendingReasonRecoveryRequired && fresh.Output["startup_interrupted"] == true {
		if err := authorizeWorkflowNodeResultReport(node, n); err != nil {
			return n, err
		}
		if n.SessionKey == "" || n.RunID != run.ID || n.NodeID != node.ID || n.Status != RunflowNodeRunning {
			return n, ErrRunConflict
		}
		// 只恢复收尾权，绝不清掉 started_at、换代或再次派发。并发取消、换绑、待答均优先。
		res, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status=?,pending_reason='',finished_at='',updated_at=?
 WHERE id=? AND run_id=? AND node_id=? AND session_key=? AND binding_version=? AND execution_gen=?
 AND status=? AND pending_reason=? AND started_at<>'' AND not_before=''
 AND json_extract(output_json,'$.parked')='recovery_required' AND json_extract(output_json,'$.startup_interrupted')=1
 AND EXISTS (SELECT 1 FROM task_execution_engines e JOIN tasks t ON t.id=e.task_id
 WHERE e.task_id=? AND t.archived_at='' AND e.engine=? AND e.runflow_id=runflow_nodes.run_id AND t.status=?
 AND NOT EXISTS (SELECT 1 FROM pending_asks a WHERE a.task_id=t.id AND a.status IN ('pending','approved','executing','execution_unknown'))
 AND NOT EXISTS (SELECT 1 FROM stop_scopes s WHERE s.task_id=t.id AND s.state IN ('sealed','confirmed')))`,
			RunflowNodeRunning, time.Now().UTC().Format(time.RFC3339Nano), n.ID, n.RunID, n.NodeID, n.SessionKey, n.BindingVersion, n.ExecutionGen,
			RunflowNodePending, RunflowNodePendingReasonRecoveryRequired, run.TaskID, EngineWorkflow, StatusRunning)
		if err != nil {
			return n, err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return n, err
		}
		if count != 1 {
			return n, ErrRunConflict
		}
	}
	return s.finalizeWorkflowNodeResult(ctx, store, run, node, n, result)
}
