package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type ProjectCutoverClaimRequest struct {
	RootID             string
	TaskID             string
	Binding            ProjectContext
	ExpectedGeneration int64
	Side               ProjectCutoverSide
	EffectID           string
}

type ProjectCutoverSettleRequest struct {
	RootID       string
	TaskID       string
	EffectID     string
	Side         ProjectCutoverSide
	Outcome      ProjectCutoverOutcome
	EvidenceJSON string
	RunID        string
}

func validCutoverSide(side ProjectCutoverSide) bool {
	return side == ProjectCutoverSideLegacy || side == ProjectCutoverSideProject
}

func loadCutoverClaimTx(ctx context.Context, tx queryRower, rootID, taskID, effectID string) (ProjectCutoverClaim, bool, error) {
	var claim ProjectCutoverClaim
	var created, updated string
	err := tx.QueryRowContext(ctx, `
SELECT root_id, task_id, effect_id, side, state, generation, binding_revision,
       binding_hash, evidence_json, run_id, created_at, updated_at
FROM project_task_cutover_claims WHERE root_id = ? AND task_id = ? AND effect_id = ?`,
		rootID, taskID, effectID).Scan(
		&claim.RootID, &claim.TaskID, &claim.EffectID, &claim.Side, &claim.State,
		&claim.Generation, &claim.BindingRevision, &claim.BindingHash,
		&claim.EvidenceJSON, &claim.RunID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectCutoverClaim{}, false, nil
	}
	if err != nil {
		return ProjectCutoverClaim{}, false, fmt.Errorf("project cutover: load claim: %w", err)
	}
	claim.CreatedAt, claim.UpdatedAt = parseProjectTime(created), parseProjectTime(updated)
	return claim, true, nil
}

func sameCutoverClaimIdentity(claim ProjectCutoverClaim, side ProjectCutoverSide, generation int64, hash string) bool {
	return claim.Side == side && claim.Generation == generation && claim.BindingHash == hash
}

// ClaimExecution 是两个入口（旧 ApplyRouteActions / 项目动作与通知端）共用的
// 执行认领 API：同一任务同一 effect_id 只能由当前归属方领取一次。冻结期间
// 两侧一律拒绝，含重放；已解析的 claim 仍保留，跨切换不能复用同一效果号。
func (c *ProjectCutoverStore) ClaimExecution(ctx context.Context, req ProjectCutoverClaimRequest) (ProjectCutoverClaim, error) {
	return c.claimExecution(ctx, req, "")
}

func (c *ProjectCutoverStore) claimExecution(ctx context.Context, req ProjectCutoverClaimRequest, wakeID string) (ProjectCutoverClaim, error) {
	if err := c.requireStore(); err != nil {
		return ProjectCutoverClaim{}, err
	}
	rootID, taskID, binding, err := c.normalizeTarget(req.RootID, req.TaskID, req.Binding)
	if err != nil {
		return ProjectCutoverClaim{}, err
	}
	effectID := strings.TrimSpace(req.EffectID)
	if !validCutoverSide(req.Side) || effectID == "" || len(effectID) > 256 || req.ExpectedGeneration < 0 {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: claim requires side, effect id and non-negative generation",
			ErrProjectCutoverInvalidRequest)
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectCutoverClaim{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCutoverClaim{}, err
	}
	defer tx.Rollback()
	if wakeID != "" {
		if err := checkProjectWakeClaim(ctx, tx, taskID, wakeID, effectID); err != nil {
			return ProjectCutoverClaim{}, err
		}
	}
	if _, err := verifyCutoverTaskBindingTx(ctx, tx, rootID, taskID, binding); err != nil {
		return ProjectCutoverClaim{}, err
	}
	rec, ok, err := loadCutoverRecordTx(ctx, tx, rootID, taskID)
	if err != nil {
		return ProjectCutoverClaim{}, err
	}
	owner, phase, generation := ProjectCutoverSideLegacy, ProjectCutoverPhaseActive, int64(0)
	if !ok && c.store.scopeSource == nil {
		return ProjectCutoverClaim{}, ErrProjectCutoverBindingMismatch
	}
	if ok {
		if rec.binding != binding {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: recorded binding is stale", ErrProjectCutoverBindingMismatch)
		}
		owner, phase, generation = rec.owner, rec.phase, rec.generation
	}
	if phase == ProjectCutoverPhaseFrozen {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: new and replayed claims are blocked", ErrProjectCutoverFrozen)
	}
	if req.ExpectedGeneration != generation {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: have %d, want %d", ErrProjectCutoverGenerationConflict, generation, req.ExpectedGeneration)
	}
	if owner != req.Side {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: owner is %s, caller is %s", ErrProjectCutoverWrongOwner, owner, req.Side)
	}
	hash := projectCutoverBindingDigest(binding)
	claim, found, err := loadCutoverClaimTx(ctx, tx, rootID, taskID, effectID)
	if err != nil {
		return ProjectCutoverClaim{}, err
	}
	if found {
		if !sameCutoverClaimIdentity(claim, req.Side, generation, hash) {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: effect %s was already claimed by side=%s generation=%d",
				ErrProjectCutoverClaimConflict, effectID, claim.Side, claim.Generation)
		}
		claim.Replayed = true
		return claim, nil
	}
	now := formatProjectTime(c.clockNow())
	res, err := tx.ExecContext(ctx, `
INSERT INTO project_task_cutover_claims(
  root_id, task_id, effect_id, side, state, generation, binding_revision,
  binding_hash, evidence_json, run_id, created_at, updated_at
) VALUES (?, ?, ?, ?, 'claimed', ?, ?, ?, '', '', ?, ?)
ON CONFLICT(root_id, task_id, effect_id) DO NOTHING`,
		rootID, taskID, effectID, req.Side, generation, binding.Revision, hash, now, now)
	if err != nil {
		return ProjectCutoverClaim{}, fmt.Errorf("project cutover: insert claim: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return ProjectCutoverClaim{}, err
	} else if n == 0 {
		claim, found, err = loadCutoverClaimTx(ctx, tx, rootID, taskID, effectID)
		if err != nil {
			return ProjectCutoverClaim{}, err
		}
		if !found || !sameCutoverClaimIdentity(claim, req.Side, generation, hash) {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: effect %s concurrent claim conflict", ErrProjectCutoverClaimConflict, effectID)
		}
		claim.Replayed = true
		return claim, nil
	}
	claim, found, err = loadCutoverClaimTx(ctx, tx, rootID, taskID, effectID)
	if err != nil || !found {
		return ProjectCutoverClaim{}, fmt.Errorf("project cutover: reload inserted claim: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectCutoverClaim{}, err
	}
	return claim, nil
}

// SettleExecution 结清一笔认领。resolved 必须有可核对的证据；unknown 表示
// 未决/失联，claim 继续保持阻塞，直到后来带证据显式结清；没有自动解封路径。
func (c *ProjectCutoverStore) SettleExecution(ctx context.Context, req ProjectCutoverSettleRequest) (ProjectCutoverClaim, error) {
	if err := c.requireStore(); err != nil {
		return ProjectCutoverClaim{}, err
	}
	rootID, taskID := strings.TrimSpace(req.RootID), strings.TrimSpace(req.TaskID)
	effectID := strings.TrimSpace(req.EffectID)
	if rootID == "" || taskID == "" || effectID == "" || !validCutoverSide(req.Side) {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: settle requires root, task, effect and side", ErrProjectCutoverInvalidRequest)
	}
	if c.store.root.ID != "" && rootID != c.store.root.ID {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: root %q is not local root %q",
			ErrProjectCutoverTargetMismatch, rootID, c.store.root.ID)
	}
	evidence := strings.TrimSpace(req.EvidenceJSON)
	runID := strings.TrimSpace(req.RunID)
	if evidence != "" && !json.Valid([]byte(evidence)) {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: evidence is not valid JSON", ErrProjectCutoverInvalidRequest)
	}
	switch req.Outcome {
	case ProjectCutoverOutcomeResolved:
		if evidence == "" {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: resolved settlement requires evidence", ErrProjectCutoverEvidenceMissing)
		}
	case ProjectCutoverOutcomeUnknown:
	default:
		return ProjectCutoverClaim{}, fmt.Errorf("%w: unknown settlement outcome %q", ErrProjectCutoverInvalidRequest, req.Outcome)
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectCutoverClaim{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCutoverClaim{}, err
	}
	defer tx.Rollback()
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE id = ?`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: %s", ErrProjectCutoverTaskNotFound, taskID)
	}
	if err != nil {
		return ProjectCutoverClaim{}, fmt.Errorf("project cutover: load task: %w", err)
	}
	if task.RootID != rootID {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: task root %q != %q", ErrProjectCutoverTargetMismatch, task.RootID, rootID)
	}
	if runID != "" {
		var runTask string
		err := tx.QueryRowContext(ctx, `SELECT task_id FROM runflows WHERE id = ?`, runID).Scan(&runTask)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && runTask != taskID) {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: run %s does not belong to task %s", ErrProjectCutoverEvidenceMissing, runID, taskID)
		}
		if err != nil {
			return ProjectCutoverClaim{}, fmt.Errorf("project cutover: load evidence run: %w", err)
		}
	}
	claim, found, err := loadCutoverClaimTx(ctx, tx, rootID, taskID, effectID)
	if err != nil {
		return ProjectCutoverClaim{}, err
	}
	if !found {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: %s", ErrProjectCutoverClaimNotFound, effectID)
	}
	if claim.Side != req.Side {
		return ProjectCutoverClaim{}, fmt.Errorf("%w: claim side %s != %s", ErrProjectCutoverClaimConflict, claim.Side, req.Side)
	}
	now := formatProjectTime(c.clockNow())
	switch req.Outcome {
	case ProjectCutoverOutcomeResolved:
		if claim.State == ProjectCutoverClaimResolved {
			if claim.EvidenceJSON != evidence || claim.RunID != runID {
				return ProjectCutoverClaim{}, fmt.Errorf("%w: claim already settled with different evidence", ErrProjectCutoverClaimConflict)
			}
			return claim, nil
		}
		res, err := tx.ExecContext(ctx, `
UPDATE project_task_cutover_claims SET state='resolved', evidence_json=?, run_id=?, updated_at=?
WHERE root_id=? AND task_id=? AND effect_id=? AND side=? AND state IN ('claimed','unknown')`,
			evidence, runID, now, rootID, taskID, effectID, req.Side)
		if err != nil {
			return ProjectCutoverClaim{}, fmt.Errorf("project cutover: resolve claim: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: resolve claim changed no row", ErrProjectCutoverClaimConflict)
		}
	case ProjectCutoverOutcomeUnknown:
		if claim.State == ProjectCutoverClaimResolved {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: resolved claim cannot become unknown", ErrProjectCutoverClaimConflict)
		}
		if claim.State == ProjectCutoverClaimUnknown {
			return claim, nil
		}
		res, err := tx.ExecContext(ctx, `
UPDATE project_task_cutover_claims SET state='unknown', evidence_json=?, run_id=?, updated_at=?
WHERE root_id=? AND task_id=? AND effect_id=? AND side=? AND state='claimed'`,
			evidence, runID, now, rootID, taskID, effectID, req.Side)
		if err != nil {
			return ProjectCutoverClaim{}, fmt.Errorf("project cutover: mark claim unknown: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ProjectCutoverClaim{}, fmt.Errorf("%w: unknown claim changed no row", ErrProjectCutoverClaimConflict)
		}
	}
	claim, found, err = loadCutoverClaimTx(ctx, tx, rootID, taskID, effectID)
	if err != nil || !found {
		return ProjectCutoverClaim{}, fmt.Errorf("project cutover: reload settled claim: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectCutoverClaim{}, err
	}
	return claim, nil
}
