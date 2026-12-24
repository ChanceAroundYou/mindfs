package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ResolveDirectInterventionTarget 解析会话所属 Task 及当前委托代次。
// 同一 main 会话可能先后绑定多个 runflow 节点，取最新绑定的节点及其
// binding_version / execution_gen，避免把干预挂到旧代次上。
func (s *Service) ResolveDirectInterventionTarget(ctx context.Context, rootID, sessionKey string) (DirectInterventionTarget, bool, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return DirectInterventionTarget{}, false, nil
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return DirectInterventionTarget{}, false, err
	}
	taskID, err := store.TaskIDForSession(ctx, sessionKey)
	if err != nil {
		return DirectInterventionTarget{}, false, err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return DirectInterventionTarget{}, false, nil
	}
	target := DirectInterventionTarget{
		RootID: rootID, TaskID: taskID, SessionKey: sessionKey,
	}
	if err := resolveDirectInterventionNode(ctx, store.db, &target); err != nil {
		return DirectInterventionTarget{}, false, err
	}
	return target, true, nil
}

func resolveDirectInterventionNode(ctx context.Context, db *sql.DB, target *DirectInterventionTarget) error {
	err := db.QueryRowContext(ctx, `
SELECT nr.run_id, nr.id, nr.node_id, nr.binding_version, nr.execution_gen
FROM runflow_nodes nr
JOIN runflows r ON r.id = nr.run_id
WHERE r.task_id=? AND nr.session_key=?
ORDER BY nr.updated_at DESC, nr.id DESC
LIMIT 1`, target.TaskID, target.SessionKey).Scan(
		&target.RunflowID, &target.RunflowNodeID, &target.NodeID,
		&target.BindingVersion, &target.ExecutionGen)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("direct intervention: resolve node target: %w", err)
	}
	var runID string
	err = db.QueryRowContext(ctx, `
SELECT id FROM runflows
WHERE task_id=? AND session_key=?
ORDER BY updated_at DESC, id DESC
LIMIT 1`, target.TaskID, target.SessionKey).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("direct intervention: resolve runflow target: %w", err)
	}
	target.RunflowID = runID
	return nil
}

// RecordDirectIntervention 是 A 侧登记干预的便捷入口，复用同一 TaskStore 账本。
func (s *Service) RecordDirectIntervention(ctx context.Context, in DirectInterventionInput) (DirectIntervention, bool, error) {
	store, err := s.taskStore(in.RootID)
	if err != nil {
		return DirectIntervention{}, false, err
	}
	return store.ProjectInterventions().Record(ctx, in)
}

// StopDirectIntervention 先原子落盘 stop 干预与本地 fence，再立即走既有控制路径打断
// 当前回合：节点目标走 InterruptWorkflowNodeForRouter，主会话走窄会话取消端口。
// 控制失败时保留 pending fence，重放同一 intervention_id 可再次尝试且成功后不重复打断。
func (s *Service) StopDirectIntervention(ctx context.Context, in DirectInterventionInput) (DirectIntervention, bool, error) {
	if kind := strings.TrimSpace(in.Kind); kind != "" && kind != DirectInterventionKindStop {
		return DirectIntervention{}, false, fmt.Errorf("%w: stop requires kind %q, got %q", ErrDirectInterventionInvalid, DirectInterventionKindStop, kind)
	}
	in.Kind = DirectInterventionKindStop
	store, err := s.taskStore(in.RootID)
	if err != nil {
		return DirectIntervention{}, false, err
	}
	pi := store.ProjectInterventions()
	rec, created, err := pi.Record(ctx, in)
	if err != nil {
		return DirectIntervention{}, false, err
	}
	if rec.ControlState == DirectInterventionControlApplied {
		return rec, created, nil
	}
	if err := s.applyDirectInterventionStopControl(ctx, rec); err != nil {
		return rec, created, err
	}
	updated, err := pi.markControlApplied(ctx, rec.InterventionID)
	if err != nil {
		return rec, created, err
	}
	return updated, created, nil
}

func (s *Service) applyDirectInterventionStopControl(ctx context.Context, rec DirectIntervention) error {
	reason := "direct intervention stop: " + rec.InterventionID
	if strings.TrimSpace(rec.RunflowNodeID) != "" {
		return s.InterruptWorkflowNodeForRouter(ctx, rec.RootID, rec.TaskID, rec.RunflowNodeID, reason)
	}
	cancel := s.sessionTurnCancellerFn()
	if cancel == nil {
		return fmt.Errorf("%w: session turn canceller not configured", ErrDirectInterventionUnavailable)
	}
	return cancel(ctx, rec.RootID, rec.SessionKey)
}

func (s *ProjectInterventionStore) markControlApplied(ctx context.Context, interventionID string) (DirectIntervention, error) {
	now := formatProjectTime(s.clockNow())
	if _, err := s.db.ExecContext(ctx, `
UPDATE project_direct_interventions SET control_state=?, updated_at=?
WHERE intervention_id=?`, DirectInterventionControlApplied, now, interventionID); err != nil {
		return DirectIntervention{}, fmt.Errorf("direct intervention: mark control applied: %w", err)
	}
	return s.Get(ctx, interventionID)
}

// SetProjectInterventionRouterLink 注册某 root 的 Router 通知链路，供主控/3c 装配。
func (s *Service) SetProjectInterventionRouterLink(rootID string, link ProjectInterventionRouterLink) error {
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	store.SetProjectInterventionRouterLink(link)
	return nil
}
