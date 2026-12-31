package kanban

import (
	"context"
	"errors"
	"time"
)

// 只跟踪启动对账确认活跃、且没有本进程 driver 的执行。进程再退出时，
// 下一次启动从节点行重新判定。不要用普通 running 行推断 driver 已丢失。
type recoveredExecution struct {
	root, task, run, id, node, session string
	gen, binding                       int64
}

func (s *Service) watchRecoveredExecution(root, task string, n RunflowNode) {
	key := recoveredExecution{root, task, n.RunID, n.ID, n.NodeID, n.SessionKey, n.ExecutionGen, n.BindingVersion}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoveredLive == nil {
		s.recoveredLive = make(map[recoveredExecution]bool)
	}
	if _, exists := s.recoveredLive[key]; !exists {
		s.recoveredLive[key] = false
	}
}

func (s *Service) recheckLiveExecutions(ctx context.Context, root string, store *TaskStore) error {
	s.mu.Lock()
	var batch []recoveredExecution
	for k, busy := range s.recoveredLive {
		if k.root == root && !busy && s.workflowDrives[workflowDriveKey(root, k.task)] == nil {
			batch = append(batch, k)
			s.recoveredLive[k] = true
			if len(batch) >= routerProbePerTickLimit {
				break
			}
		}
	}
	s.mu.Unlock()
	var first error
	for _, k := range batch {
		done, err := s.recheckLiveExecution(ctx, store, k)
		s.mu.Lock()
		if done {
			delete(s.recoveredLive, k)
		} else {
			s.recoveredLive[k] = false
		}
		s.mu.Unlock()
		if first == nil {
			first = err
		}
	}
	return first
}

const lateRecoveryReason = "startup_live_session_result_unknown"

// 预检和落库使用相同的任务、绑定、停止与待决操作条件。
const liveRecoveryAllowed = `EXISTS (SELECT 1 FROM task_execution_engines e JOIN tasks t ON t.id=e.task_id
 JOIN runflows r ON r.id=e.runflow_id AND r.task_id=t.id
 WHERE e.runflow_id=? AND e.engine='workflow' AND t.status='running' AND t.archived_at=''
 AND NOT EXISTS (SELECT 1 FROM pending_asks a WHERE a.task_id=t.id AND a.status IN ('pending','answering','approved','executing','execution_unknown'))
 AND NOT EXISTS (SELECT 1 FROM stop_scopes sc WHERE sc.task_id=t.id AND sc.state IN ('sealed','confirmed')))`

// ListRunflowEvents 将 JSON 数字解码为 float64，缺失字段或不能精确表示的代次不作证据。
func matchesRecoveredResult(ev RunflowEvent, n RunflowNode) bool {
	p := ev.Payload
	return ev.Type == WorkflowEventNodeAgentDone && ev.RunID == n.RunID && ev.NodeID == n.NodeID && ev.RunflowNodeID == n.ID &&
		p["session_key"] == n.SessionKey && n.ExecutionGen >= 0 && n.ExecutionGen < 1<<53 && p["execution_gen"] == float64(n.ExecutionGen) &&
		n.BindingVersion >= 0 && n.BindingVersion < 1<<53 && p["binding_version"] == float64(n.BindingVersion)
}

func (s *Service) liveRecoveryReady(ctx context.Context, store *TaskStore, k recoveredExecution) (bool, error) {
	s.mu.Lock()
	driving := s.workflowDrives[workflowDriveKey(k.root, k.task)] != nil
	s.mu.Unlock()
	live, known := s.sessionLiveState(k.session)
	if driving || known && live.Active || s.sessionRunning(k.session) || !known && !s.sessionProbeConfigured() {
		return false, nil
	}
	var allowed bool
	err := store.db.QueryRowContext(ctx, "SELECT "+liveRecoveryAllowed, k.run).Scan(&allowed)
	return allowed, err
}

func (s *Service) recheckLiveExecution(ctx context.Context, store *TaskStore, k recoveredExecution) (bool, error) {
	n, err := store.RunflowNodeByID(ctx, k.id)
	if err != nil {
		if errors.Is(err, ErrRunflowNodeNotFound) {
			return true, nil
		}
		return false, err
	}
	if n.Status != RunflowNodeRunning || n.PendingReason != "" || n.RunID != k.run || n.NodeID != k.node || n.SessionKey != k.session || n.ExecutionGen != k.gen || n.BindingVersion != k.binding {
		return true, nil
	}
	if ok, err := s.liveRecoveryReady(ctx, store, k); err != nil || !ok {
		return false, err
	}
	run, err := store.RunflowByID(ctx, k.run)
	if err != nil || run.TaskID != k.task {
		return err == nil, err
	}
	events, err := store.ListRunflowEvents(ctx, k.run)
	if err != nil {
		return false, err
	}
	for _, ev := range events {
		if !matchesRecoveredResult(ev, n) {
			continue
		}
		output, ok := ev.Payload["output"].(map[string]any)
		if !ok {
			continue
		}
		resumed, err := s.resumeRecoveredMerge(ctx, store, k.run, n, output, &k)
		if err != nil || !resumed {
			return false, err
		}
		if ok, err := s.liveRecoveryReady(ctx, store, k); err != nil || !ok {
			return true, err
		}
		return true, s.WakeRunflow(ctx, k.root, k.task, "startup_reconcile")
	}
	unlock := s.lockWorkflowNodeFinish(n.ID)
	if ok, err := s.liveRecoveryReady(ctx, store, k); err != nil || !ok {
		unlock()
		return false, err
	}
	changed, err := store.MarkRunflowNodeRecoveryPending(ctx, n, lateRecoveryReason)
	unlock()
	if err != nil || !changed {
		return false, err
	}
	fresh, err := store.RunflowNodeByID(ctx, k.id)
	if err != nil {
		return true, err
	}
	if n.LoopPath == "" {
		applied, err := s.saveWorkflowNodeProjection(ctx, store, run, n, RunflowNodePending, fresh.Output)
		if err != nil || !applied {
			return true, err
		}
	}
	// 仅释放已停放的当前执行。并行节点、停止决定和新的执行代次优先。
	res, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='pending',updated_at=? WHERE id=? AND status='running'
 AND EXISTS (SELECT 1 FROM runflow_nodes WHERE id=? AND run_id=? AND execution_gen=? AND binding_version=?
 AND session_key=? AND pending_reason='recovery_required' AND status='pending')
 AND NOT EXISTS (SELECT 1 FROM runflow_nodes WHERE run_id=? AND id<>? AND status IN ('running','pending'))
 AND `+liveRecoveryAllowed, store.now().UTC().Format(time.RFC3339Nano), k.task, k.id, k.run, k.gen, k.binding, k.session, k.run, k.id, k.run)
	if err != nil {
		return true, err
	}
	count, err := res.RowsAffected()
	if count == 1 {
		s.settleWorkflowReplyUnknown(ctx, store, k.run)
		if store.onExecRelease != nil {
			store.onExecRelease(ctx, k.root, k.task)
		}
		s.broadcastTask(ctx, store, k.task)
	}
	return true, err
}
