package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Freeze 冻结当前调度归属并阻断两侧新领取。缺记录时按旧方活跃建立记录并冻结；
// 已冻结记录在同一代次与同一权威绑定下幂等；换绑后允许按权威新绑定、同代次
// CAS 重新锚定冻结（不改变归属方）。
func (c *ProjectCutoverStore) Freeze(ctx context.Context, req ProjectCutoverRequest) (ProjectCutoverState, error) {
	if err := c.requireStore(); err != nil {
		return ProjectCutoverState{}, err
	}
	rootID, taskID, binding, err := c.normalizeTarget(req.RootID, req.TaskID, req.Binding)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if req.ExpectedGeneration < 0 {
		return ProjectCutoverState{}, fmt.Errorf("%w: negative generation", ErrProjectCutoverInvalidRequest)
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectCutoverState{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	defer tx.Rollback()
	if _, err := verifyCutoverTaskBindingTx(ctx, tx, rootID, taskID, binding); err != nil {
		return ProjectCutoverState{}, err
	}
	rec, ok, err := loadCutoverRecordTx(ctx, tx, rootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	now := c.clockNow()
	nowText := formatProjectTime(now)
	if !ok {
		if req.ExpectedGeneration != 0 {
			return ProjectCutoverState{}, fmt.Errorf("%w: implicit legacy is generation 0", ErrProjectCutoverGenerationConflict)
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO project_task_cutover(
  root_id, task_id, project_id, context_key, owner_id, node_id, root_instance,
  binding_revision, binding_task_id, session_key, owner_side, phase, generation,
  created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'frozen', 1, ?, ?)
ON CONFLICT(root_id, task_id) DO NOTHING`,
			rootID, taskID, binding.ProjectID, binding.ContextKey, binding.OwnerID,
			binding.NodeID, binding.RootInstance, binding.Revision, binding.TaskID,
			binding.SessionKey, ProjectCutoverSideLegacy, nowText, nowText)
		if err != nil {
			return ProjectCutoverState{}, fmt.Errorf("project cutover: insert frozen state: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ProjectCutoverState{}, fmt.Errorf("%w: concurrent freeze", ErrProjectCutoverGenerationConflict)
		}
		unresolved, err := countCutoverUnresolvedClaimsTx(ctx, tx, rootID, taskID)
		if err != nil {
			return ProjectCutoverState{}, err
		}
		state := ProjectCutoverState{
			RootID: rootID, TaskID: taskID, Binding: binding,
			Owner: ProjectCutoverSideLegacy, Phase: ProjectCutoverPhaseFrozen,
			Generation: 1, Recorded: true, UnresolvedClaims: unresolved, UpdatedAt: now,
		}
		if err := tx.Commit(); err != nil {
			return ProjectCutoverState{}, err
		}
		return state, nil
	}
	if req.ExpectedGeneration != rec.generation {
		return ProjectCutoverState{}, fmt.Errorf("%w: have %d, want %d",
			ErrProjectCutoverGenerationConflict, rec.generation, req.ExpectedGeneration)
	}
	if rec.phase == ProjectCutoverPhaseFrozen && rec.binding == binding {
		unresolved, err := countCutoverUnresolvedClaimsTx(ctx, tx, rootID, taskID)
		if err != nil {
			return ProjectCutoverState{}, err
		}
		return cutoverState(rootID, taskID, binding, rec, unresolved), nil
	}
	nextGen := rec.generation + 1
	res, err := tx.ExecContext(ctx, `
UPDATE project_task_cutover SET
  project_id=?, context_key=?, owner_id=?, node_id=?, root_instance=?,
  binding_revision=?, binding_task_id=?, session_key=?, phase='frozen',
  generation=?, updated_at=?
WHERE root_id=? AND task_id=? AND generation=? AND owner_side=? AND phase=?`,
		binding.ProjectID, binding.ContextKey, binding.OwnerID, binding.NodeID,
		binding.RootInstance, binding.Revision, binding.TaskID, binding.SessionKey,
		nextGen, nowText, rootID, taskID, rec.generation, rec.owner, rec.phase)
	if err != nil {
		return ProjectCutoverState{}, fmt.Errorf("project cutover: freeze state: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ProjectCutoverState{}, fmt.Errorf("%w: freeze CAS lost", ErrProjectCutoverGenerationConflict)
	}
	unresolved, err := countCutoverUnresolvedClaimsTx(ctx, tx, rootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	rec.binding, rec.phase, rec.generation, rec.updatedAt = binding, ProjectCutoverPhaseFrozen, nextGen, now
	if err := tx.Commit(); err != nil {
		return ProjectCutoverState{}, err
	}
	return cutoverState(rootID, taskID, binding, rec, unresolved), nil
}

// SwitchToProject 在冻结且已核清认领与在途工作后把任务交给唯一项目负责人。
func (c *ProjectCutoverStore) SwitchToProject(ctx context.Context, req ProjectCutoverRequest) (ProjectCutoverState, error) {
	return c.transitionCutoverOwner(ctx, req, ProjectCutoverSideProject)
}

// RollbackToLegacy 同样必须先冻结并核清效果，再把调度归还旧方；记录与认领保留。
func (c *ProjectCutoverStore) RollbackToLegacy(ctx context.Context, req ProjectCutoverRequest) (ProjectCutoverState, error) {
	return c.transitionCutoverOwner(ctx, req, ProjectCutoverSideLegacy)
}

func (c *ProjectCutoverStore) transitionCutoverOwner(ctx context.Context, req ProjectCutoverRequest, target ProjectCutoverSide) (ProjectCutoverState, error) {
	if err := c.requireStore(); err != nil {
		return ProjectCutoverState{}, err
	}
	rootID, taskID, binding, err := c.normalizeTarget(req.RootID, req.TaskID, req.Binding)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if req.ExpectedGeneration < 0 || !validCutoverSide(target) {
		return ProjectCutoverState{}, fmt.Errorf("%w: invalid transition", ErrProjectCutoverInvalidRequest)
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectCutoverState{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	defer tx.Rollback()
	taskStatus, err := verifyCutoverTaskBindingTx(ctx, tx, rootID, taskID, binding)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	rec, ok, err := loadCutoverRecordTx(ctx, tx, rootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if !ok {
		return ProjectCutoverState{}, fmt.Errorf("%w: no recorded freeze", ErrProjectCutoverNotFrozen)
	}
	if rec.phase != ProjectCutoverPhaseFrozen {
		return ProjectCutoverState{}, fmt.Errorf("%w: current phase is %s", ErrProjectCutoverNotFrozen, rec.phase)
	}
	if req.ExpectedGeneration != rec.generation {
		return ProjectCutoverState{}, fmt.Errorf("%w: have %d, want %d",
			ErrProjectCutoverGenerationConflict, rec.generation, req.ExpectedGeneration)
	}
	if rec.binding != binding {
		return ProjectCutoverState{}, fmt.Errorf("%w: re-freeze against current project context first", ErrProjectCutoverBindingMismatch)
	}
	if err := verifyCutoverQuiescentTx(ctx, tx, rootID, taskID, taskStatus); err != nil {
		return ProjectCutoverState{}, err
	}
	now := c.clockNow()
	nextGen := rec.generation + 1
	res, err := tx.ExecContext(ctx, `
UPDATE project_task_cutover SET owner_side=?, phase='active', generation=?, updated_at=?
WHERE root_id=? AND task_id=? AND generation=? AND owner_side=? AND phase='frozen'`,
		target, nextGen, formatProjectTime(now), rootID, taskID, rec.generation, rec.owner)
	if err != nil {
		return ProjectCutoverState{}, fmt.Errorf("project cutover: transition owner: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ProjectCutoverState{}, fmt.Errorf("%w: transition CAS lost", ErrProjectCutoverGenerationConflict)
	}
	rec.owner, rec.phase, rec.generation, rec.updatedAt = target, ProjectCutoverPhaseActive, nextGen, now
	if err := tx.Commit(); err != nil {
		return ProjectCutoverState{}, err
	}
	return cutoverState(rootID, taskID, binding, rec, 0), nil
}

// verifyCutoverQuiescentTx 只信服务端权威事实：未结清认领、运行中任务、未终结
// 节点或缺失的绑定 Run 都保守拒绝切换/回退，不做超时自动解封。
func verifyCutoverQuiescentTx(ctx context.Context, tx *sql.Tx, rootID, taskID, taskStatus string) error {
	unresolved, err := countCutoverUnresolvedClaimsTx(ctx, tx, rootID, taskID)
	if err != nil {
		return err
	}
	if unresolved > 0 {
		return fmt.Errorf("%w: %d unresolved execution claims", ErrProjectCutoverPendingEffects, unresolved)
	}
	if taskStatus == StatusRunning {
		return fmt.Errorf("%w: task is running", ErrProjectCutoverPendingEffects)
	}
	engine, boundRunID := EngineConversation, ""
	err = tx.QueryRowContext(ctx, `SELECT engine, runflow_id FROM task_execution_engines WHERE task_id = ?`, taskID).
		Scan(&engine, &boundRunID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("project cutover: load task engine: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) || engine == "legacy" {
		engine = EngineConversation
	}
	if engine != EngineConversation && engine != EngineWorkflow {
		return fmt.Errorf("%w: unknown task engine %q", ErrProjectCutoverEvidenceMissing, engine)
	}
	var run *Runflow
	if engine == EngineWorkflow && strings.TrimSpace(boundRunID) != "" {
		run, err = scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id = ?`,
			strings.TrimSpace(boundRunID)))
		if errors.Is(err, ErrRunflowNotFound) {
			return fmt.Errorf("%w: bound run %s is missing", ErrProjectCutoverEvidenceMissing, boundRunID)
		}
		if err != nil {
			return fmt.Errorf("project cutover: load bound run: %w", err)
		}
	} else {
		run, err = scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows
WHERE task_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, taskID))
		if errors.Is(err, ErrRunflowNotFound) {
			run = nil
		} else if err != nil {
			return fmt.Errorf("project cutover: load latest run: %w", err)
		}
	}
	if run == nil {
		return nil
	}
	if run.TaskID != taskID {
		return fmt.Errorf("%w: run %s belongs to task %s", ErrProjectCutoverTargetMismatch, run.ID, run.TaskID)
	}
	nodes, err := listRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return fmt.Errorf("project cutover: list run nodes: %w", err)
	}
	latest := workflowLatestTopLevelRunflowNodes(nodes)
	for _, node := range run.Graph.Nodes {
		state := effectiveNodeStatus(node.ID, run.NodeStates, latest[node.ID].Status)
		if !workflowNodeStateTerminal(state) {
			return fmt.Errorf("%w: run %s node %s is %s", ErrProjectCutoverPendingEffects, run.ID, node.ID, state)
		}
	}
	return nil
}
