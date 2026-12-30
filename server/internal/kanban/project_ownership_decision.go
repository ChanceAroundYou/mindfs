package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 1b 项目决定版本（G-WTQ）。
//
// 主控按 expected_version 条件写入决定并递增版本；同 request_id 重放幂等，
// 过期版本被拒。这里只落决定与收据，不实现 1c 的许可事务。

func (o *ProjectOwnership) WriteProjectDecision(ctx context.Context, ref projectref.ProjectRef,
	req ProjectDecisionWrite) (ProjectDecision, error) {
	return o.writeProjectDecision(ctx, ref, req, false)
}

// appendProjectDecision assigns the next history version inside the write transaction.
func (o *ProjectOwnership) appendProjectDecision(ctx context.Context, ref projectref.ProjectRef, req ProjectDecisionWrite) (ProjectDecision, error) {
	return o.writeProjectDecision(ctx, ref, req, true)
}

func (o *ProjectOwnership) writeProjectDecision(ctx context.Context, ref projectref.ProjectRef, req ProjectDecisionWrite, appendHistory bool) (ProjectDecision, error) {
	if err := validateProjectRef(ref); err != nil {
		return ProjectDecision{}, err
	}
	if err := o.requireStore(); err != nil {
		return ProjectDecision{}, err
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.DecisionID = strings.TrimSpace(req.DecisionID)
	req.Kind = strings.TrimSpace(req.Kind)
	if req.RequestID == "" || req.DecisionID == "" || req.Kind == "" || req.ExpectedVersion < 0 {
		return ProjectDecision{}, fmt.Errorf("%w: decision request id/decision id/kind required", ErrProjectInvalidRequest)
	}
	now := o.clockNow()
	tx, err := o.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDecision{}, err
	}
	defer tx.Rollback()

	existing, found, err := loadProjectDecisionByRequest(ctx, tx, req.RequestID)
	if err != nil {
		return ProjectDecision{}, err
	}
	if found {
		if existing.ProjectID != ref.ProjectID || existing.DecisionID != req.DecisionID ||
			existing.Kind != req.Kind || existing.PayloadJSON != req.PayloadJSON {
			return ProjectDecision{}, fmt.Errorf("%w: %s", ErrProjectRequestConflict, req.RequestID)
		}
		return existing, nil
	}
	var decisionProject string
	err = tx.QueryRowContext(ctx, `SELECT project_id FROM project_decisions WHERE project_id=? AND decision_id=?`,
		ref.ProjectID, req.DecisionID).Scan(&decisionProject)
	if err == nil {
		return ProjectDecision{}, fmt.Errorf("%w: decision %s already exists with another request", ErrProjectRequestConflict, req.DecisionID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ProjectDecision{}, fmt.Errorf("project ownership: check decision id: %w", err)
	}
	var current int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM project_decisions WHERE project_id = ?`, ref.ProjectID).Scan(&current); err != nil {
		return ProjectDecision{}, fmt.Errorf("project ownership: load decision version: %w", err)
	}
	if !appendHistory && req.ExpectedVersion != current {
		return ProjectDecision{}, fmt.Errorf("%w: expected %d, current %d",
			ErrProjectDecisionVersionConflict, req.ExpectedVersion, current)
	}
	nextVersion := current + 1
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_decisions (
  project_id, decision_id, version, request_id, kind, payload_json, created_at
) VALUES (?,?,?,?,?,?,?)`,
		ref.ProjectID, req.DecisionID, nextVersion, req.RequestID, req.Kind, req.PayloadJSON,
		formatProjectTime(now)); err != nil {
		return ProjectDecision{}, fmt.Errorf("project ownership: insert decision: %w", err)
	}
	payloadHash := projectPayloadHash(req.PayloadJSON)
	receiptJSON := projectReceiptJSON(req.RequestID)
	res, err := tx.ExecContext(ctx, `
INSERT INTO project_target_receipts (
  request_id, project_id, node_id, root_id, root_instance, revision, kind,
  payload_hash, payload_json, receipt_json, applied_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(request_id) DO NOTHING`,
		req.RequestID, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision,
		projectForwardKindDecision, payloadHash, req.PayloadJSON, receiptJSON, formatProjectTime(now))
	if err != nil {
		return ProjectDecision{}, fmt.Errorf("project ownership: insert decision receipt: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil {
		return ProjectDecision{}, err
	} else if affected == 0 {
		return ProjectDecision{}, fmt.Errorf("%w: request %s already has a target receipt", ErrProjectRequestConflict, req.RequestID)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE project_owners SET decision_version = ?, updated_at = ? WHERE project_id = ?`,
		nextVersion, formatProjectTime(now), ref.ProjectID); err != nil {
		return ProjectDecision{}, fmt.Errorf("project ownership: update owner decision version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectDecision{}, fmt.Errorf("project ownership: commit decision: %w", err)
	}
	return ProjectDecision{
		ProjectID: ref.ProjectID, DecisionID: req.DecisionID, Version: nextVersion,
		RequestID: req.RequestID, Kind: req.Kind, PayloadJSON: req.PayloadJSON, CreatedAt: now,
	}, nil
}

func loadProjectDecisionByRequest(ctx context.Context, q messageQueueExecer, requestID string) (ProjectDecision, bool, error) {
	var dec ProjectDecision
	var created string
	err := q.QueryRowContext(ctx, `
SELECT project_id, decision_id, version, request_id, kind, payload_json, created_at
FROM project_decisions WHERE request_id = ?`, requestID).
		Scan(&dec.ProjectID, &dec.DecisionID, &dec.Version, &dec.RequestID, &dec.Kind, &dec.PayloadJSON, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDecision{}, false, nil
	}
	if err != nil {
		return ProjectDecision{}, false, fmt.Errorf("project ownership: load decision by request: %w", err)
	}
	dec.CreatedAt = parseProjectTime(created)
	return dec, true, nil
}

func (o *ProjectOwnership) ProjectDecisionVersion(ctx context.Context, projectID string) (int64, error) {
	if err := o.requireStore(); err != nil {
		return 0, err
	}
	var version int64
	if err := o.store.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM project_decisions WHERE project_id = ?`,
		strings.TrimSpace(projectID)).Scan(&version); err != nil {
		return 0, fmt.Errorf("project ownership: load decision version: %w", err)
	}
	return version, nil
}
