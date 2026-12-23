package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 1b 跨库 forwarding（G-WTQ）。
//
// 发送端把业务写入与 pending 引用放在同一本地事务；断点补传沿用稳定
// request_id，目标端 project_target_receipts 按 request_id 去重并返回原收据。
// 丢回执时发送端保持 pending，不把「已应用到目标」误判为未应用，也不重放副作用。
// 同请求号不同内容或未知外部效果冻结为 unknown，等待负责人调查，不自动重发。

func ensureProjectForwardTx(ctx context.Context, tx *sql.Tx, env ProjectForwardEnvelope) (ProjectForwardRef, error) {
	if err := validateProjectEnvelope(env); err != nil {
		return ProjectForwardRef{}, err
	}
	if env.PayloadHash == "" {
		env.PayloadHash = projectPayloadHash(env.PayloadJSON)
	}
	now := formatProjectTime(env.CreatedAt)
	if env.CreatedAt.IsZero() {
		now = formatProjectTime(time.Now().UTC())
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO project_forward_refs (
  request_id, project_id, node_id, root_id, root_instance, revision, kind,
  payload_json, payload_hash, state, attempts, receipt_json, created_at, updated_at, delivered_at
) VALUES (?,?,?,?,?,?,?,?,?,'pending',0,'',?,?,'')
ON CONFLICT(request_id) DO NOTHING`,
		env.RequestID, env.ProjectID, env.NodeID, env.RootID, env.RootInstance, env.Revision,
		env.Kind, env.PayloadJSON, env.PayloadHash, now, now)
	if err != nil {
		return ProjectForwardRef{}, fmt.Errorf("project ownership: insert forward ref: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return ProjectForwardRef{}, fmt.Errorf("project ownership: forward ref affected: %w", err)
	}
	if affected > 0 {
		return ProjectForwardRef{
			ProjectForwardEnvelope: env, State: projectForwardPending,
			UpdatedAt: parseProjectTime(now),
		}, nil
	}
	existing, err := loadProjectForwardByRequestID(ctx, tx, env.RequestID)
	if err != nil {
		return ProjectForwardRef{}, err
	}
	if !sameProjectForwardIdentity(existing.ProjectForwardEnvelope, env) {
		return ProjectForwardRef{}, fmt.Errorf("%w: %s", ErrProjectRequestConflict, env.RequestID)
	}
	return existing, nil
}

func sameProjectForwardIdentity(a, b ProjectForwardEnvelope) bool {
	return a.ProjectID == b.ProjectID && a.NodeID == b.NodeID && a.RootID == b.RootID &&
		a.RootInstance == b.RootInstance && a.Revision == b.Revision && a.Kind == b.Kind &&
		a.PayloadHash == b.PayloadHash && a.PayloadJSON == b.PayloadJSON
}

const projectForwardColumns = `request_id, project_id, node_id, root_id, root_instance, revision, kind, ` +
	`payload_json, payload_hash, state, attempts, receipt_json, created_at, updated_at, delivered_at`

func scanProjectForward(scanner interface{ Scan(...any) error }) (ProjectForwardRef, error) {
	var ref ProjectForwardRef
	var created, updated, delivered string
	if err := scanner.Scan(&ref.RequestID, &ref.ProjectID, &ref.NodeID, &ref.RootID, &ref.RootInstance,
		&ref.Revision, &ref.Kind, &ref.PayloadJSON, &ref.PayloadHash, &ref.State, &ref.Attempts,
		&ref.ReceiptJSON, &created, &updated, &delivered); err != nil {
		return ProjectForwardRef{}, err
	}
	ref.CreatedAt = parseProjectTime(created)
	ref.UpdatedAt = parseProjectTime(updated)
	ref.DeliveredAt = parseProjectTime(delivered)
	return ref, nil
}

func loadProjectForwardByRequestID(ctx context.Context, q messageQueueExecer, requestID string) (ProjectForwardRef, error) {
	row := q.QueryRowContext(ctx, `SELECT `+projectForwardColumns+` FROM project_forward_refs WHERE request_id = ?`, requestID)
	ref, err := scanProjectForward(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectForwardRef{}, fmt.Errorf("%w: %s", ErrProjectRequestNotFound, requestID)
	}
	if err != nil {
		return ProjectForwardRef{}, fmt.Errorf("project ownership: load forward ref: %w", err)
	}
	return ref, nil
}

// ListProjectForwards 返回项目的全部转发引用（含已送达与冻结，便于诊断）。
func (o *ProjectOwnership) ListProjectForwards(ctx context.Context, projectID string) ([]ProjectForwardRef, error) {
	if err := o.requireStore(); err != nil {
		return nil, err
	}
	rows, err := o.store.db.QueryContext(ctx, `SELECT `+projectForwardColumns+`
FROM project_forward_refs WHERE project_id = ? ORDER BY created_at ASC, request_id ASC`,
		strings.TrimSpace(projectID))
	if err != nil {
		return nil, fmt.Errorf("project ownership: list forwards: %w", err)
	}
	defer rows.Close()
	var out []ProjectForwardRef
	for rows.Next() {
		ref, err := scanProjectForward(rows)
		if err != nil {
			return nil, fmt.Errorf("project ownership: scan forward ref: %w", err)
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// FlushProjectForwards 断点补传 pending 引用。主控不可达时不调用链路、不记尝试，
// 直接保留 pending 并报 ErrProjectPrimaryUnavailable；冲突/未知效果冻结不重发。
func (o *ProjectOwnership) FlushProjectForwards(ctx context.Context, projectID string) (ProjectForwardResult, error) {
	if err := o.requireStore(); err != nil {
		return ProjectForwardResult{}, err
	}
	rows, err := o.store.db.QueryContext(ctx, `SELECT `+projectForwardColumns+`
FROM project_forward_refs WHERE state = 'pending' AND project_id = ? ORDER BY created_at ASC, request_id ASC`,
		strings.TrimSpace(projectID))
	if err != nil {
		return ProjectForwardResult{}, fmt.Errorf("project ownership: list pending forwards: %w", err)
	}
	var pending []ProjectForwardRef
	for rows.Next() {
		ref, scanErr := scanProjectForward(rows)
		if scanErr != nil {
			rows.Close()
			return ProjectForwardResult{}, fmt.Errorf("project ownership: scan pending forward: %w", scanErr)
		}
		pending = append(pending, ref)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return ProjectForwardResult{}, rowsErr
	}
	if len(pending) == 0 {
		return ProjectForwardResult{}, nil
	}
	if o.link == nil || !o.link.ProjectLinkAvailable() {
		return ProjectForwardResult{Pending: len(pending)}, ErrProjectPrimaryUnavailable
	}
	var result ProjectForwardResult
	var errs []error
	for _, ref := range pending {
		receipt, deliverErr := o.link.DeliverProjectForward(ctx, ref.ProjectForwardEnvelope)
		if deliverErr != nil {
			if errors.Is(deliverErr, ErrProjectRequestConflict) {
				if markErr := o.setProjectForwardState(ctx, ref.RequestID, projectForwardUnknown, "", time.Time{}); markErr != nil {
					errs = append(errs, markErr)
				}
				result.Frozen++
				errs = append(errs, deliverErr)
				continue
			}
			// 链路失败或回执丢失：引用保持 pending，下次沿用同一请求号重试。
			result.Pending++
			if touchErr := o.touchProjectForwardAttempt(ctx, ref.RequestID, projectForwardPending, "", time.Time{}); touchErr != nil {
				errs = append(errs, touchErr)
			}
			errs = append(errs, deliverErr)
			continue
		}
		receiptJSON := receipt.ReceiptJSON
		if receiptJSON == "" {
			receiptJSON = projectReceiptJSON(ref.RequestID)
		}
		if markErr := o.setProjectForwardState(ctx, ref.RequestID, projectForwardDelivered, receiptJSON, o.clockNow()); markErr != nil {
			errs = append(errs, markErr)
			result.Pending++
			continue
		}
		result.Delivered++
	}
	return result, errors.Join(errs...)
}

func (o *ProjectOwnership) touchProjectForwardAttempt(ctx context.Context, requestID, state, receiptJSON string, deliveredAt time.Time) error {
	now := formatProjectTime(o.clockNow())
	_, err := o.store.db.ExecContext(ctx, `
UPDATE project_forward_refs SET attempts = attempts + 1, state = ?, receipt_json = ?, updated_at = ?, delivered_at = ?
WHERE request_id = ?`, state, receiptJSON, now, formatProjectTime(deliveredAt), requestID)
	if err != nil {
		return fmt.Errorf("project ownership: update forward ref: %w", err)
	}
	return nil
}

func (o *ProjectOwnership) setProjectForwardState(ctx context.Context, requestID, state, receiptJSON string, deliveredAt time.Time) error {
	if err := o.touchProjectForwardAttempt(ctx, requestID, state, receiptJSON, deliveredAt); err != nil {
		return err
	}
	return nil
}

// RequestProjectActionAuthorization 记录对新动作的授权请求。断网时不调用链路且
// 不授予本地权限；返回 ErrProjectPrimaryUnavailable，pending 引用留给重连补传。
func (o *ProjectOwnership) RequestProjectActionAuthorization(ctx context.Context, ref projectref.ProjectRef,
	req ProjectActionRequest) (ProjectForwardRef, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectForwardRef{}, err
	}
	if strings.TrimSpace(req.RequestID) == "" || strings.TrimSpace(req.ActionID) == "" {
		return ProjectForwardRef{}, fmt.Errorf("%w: authorization request id/action id required", ErrProjectInvalidRequest)
	}
	payload, err := jsonMarshal(req)
	if err != nil {
		return ProjectForwardRef{}, fmt.Errorf("project ownership: encode authorization request: %w", err)
	}
	env := newProjectEnvelope(ref, req.RequestID, projectForwardKindActionReq, payload, o.clockNow())
	return o.persistAndDeliverForward(ctx, env)
}

// RequestProjectOwnerChange 请求主控更换负责人；本地旧负责人镜像不因离线请求改写。
func (o *ProjectOwnership) RequestProjectOwnerChange(ctx context.Context, ref projectref.ProjectRef,
	ch ProjectOwnerChange) (ProjectForwardRef, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectForwardRef{}, err
	}
	if strings.TrimSpace(ch.RequestID) == "" || strings.TrimSpace(ch.OwnerID) == "" {
		return ProjectForwardRef{}, fmt.Errorf("%w: owner change request id/owner required", ErrProjectInvalidRequest)
	}
	payload, err := jsonMarshal(ch)
	if err != nil {
		return ProjectForwardRef{}, fmt.Errorf("project ownership: encode owner change: %w", err)
	}
	env := newProjectEnvelope(ref, ch.RequestID, projectForwardKindOwnerChange, payload, o.clockNow())
	return o.persistAndDeliverForward(ctx, env)
}

func (o *ProjectOwnership) persistAndDeliverForward(ctx context.Context, env ProjectForwardEnvelope) (ProjectForwardRef, error) {
	tx, err := o.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectForwardRef{}, err
	}
	defer tx.Rollback()
	ref, err := ensureProjectForwardTx(ctx, tx, env)
	if err != nil {
		return ProjectForwardRef{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectForwardRef{}, fmt.Errorf("project ownership: commit forward request: %w", err)
	}
	if o.link == nil || !o.link.ProjectLinkAvailable() {
		return ref, ErrProjectPrimaryUnavailable
	}
	if ref.State != projectForwardPending {
		return ref, nil
	}
	receipt, deliverErr := o.link.DeliverProjectForward(ctx, ref.ProjectForwardEnvelope)
	if deliverErr != nil {
		if errors.Is(deliverErr, ErrProjectRequestConflict) {
			if markErr := o.setProjectForwardState(ctx, ref.RequestID, projectForwardUnknown, "", time.Time{}); markErr != nil {
				return ref, errors.Join(deliverErr, markErr)
			}
			return ref, deliverErr
		}
		_ = o.touchProjectForwardAttempt(ctx, ref.RequestID, projectForwardPending, "", time.Time{})
		return ref, deliverErr
	}
	receiptJSON := receipt.ReceiptJSON
	if receiptJSON == "" {
		receiptJSON = projectReceiptJSON(ref.RequestID)
	}
	if markErr := o.setProjectForwardState(ctx, ref.RequestID, projectForwardDelivered, receiptJSON, o.clockNow()); markErr != nil {
		return ref, markErr
	}
	ref.State = projectForwardDelivered
	ref.ReceiptJSON = receiptJSON
	return ref, nil
}

// ApplyProjectForward 是目标设备库的幂等接收端：同一 request_id 同内容返回原收据，
// 不同内容拒绝；应用结果与收据同事务落盘。
func (s *TaskStore) ApplyProjectForward(ctx context.Context, env ProjectForwardEnvelope) (ProjectReceipt, error) {
	if err := validateProjectEnvelope(env); err != nil {
		return ProjectReceipt{}, err
	}
	computed := projectPayloadHash(env.PayloadJSON)
	if env.PayloadHash == "" {
		env.PayloadHash = computed
	} else if env.PayloadHash != computed {
		return ProjectReceipt{}, fmt.Errorf("%w: payload hash mismatch for %s", ErrProjectRequestConflict, env.RequestID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectReceipt{}, err
	}
	defer tx.Rollback()
	var existing ProjectReceipt
	var rootInstance, payloadJSON, applied string
	var revision int64
	err = tx.QueryRowContext(ctx, `
SELECT request_id, project_id, node_id, root_id, root_instance, revision, kind,
       payload_hash, payload_json, receipt_json, applied_at
FROM project_target_receipts WHERE request_id = ?`, env.RequestID).
		Scan(&existing.RequestID, &existing.ProjectID, &existing.NodeID, &existing.RootID,
			&rootInstance, &revision, &existing.Kind, &existing.PayloadHash, &payloadJSON,
			&existing.ReceiptJSON, &applied)
	switch {
	case err == nil:
		if existing.ProjectID != env.ProjectID || existing.NodeID != env.NodeID || existing.RootID != env.RootID ||
			rootInstance != env.RootInstance || revision != env.Revision || existing.Kind != env.Kind ||
			existing.PayloadHash != env.PayloadHash || payloadJSON != env.PayloadJSON {
			return ProjectReceipt{}, fmt.Errorf("%w: %s", ErrProjectRequestConflict, env.RequestID)
		}
		existing.AppliedAt = parseProjectTime(applied)
		return existing, nil
	case !errors.Is(err, sql.ErrNoRows):
		return ProjectReceipt{}, fmt.Errorf("project ownership: load target receipt: %w", err)
	}
	appliedAt := s.now().UTC()
	receiptJSON := projectReceiptJSON(env.RequestID)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_target_receipts (
  request_id, project_id, node_id, root_id, root_instance, revision, kind,
  payload_hash, payload_json, receipt_json, applied_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		env.RequestID, env.ProjectID, env.NodeID, env.RootID, env.RootInstance, env.Revision,
		env.Kind, env.PayloadHash, env.PayloadJSON, receiptJSON, formatProjectTime(appliedAt)); err != nil {
		return ProjectReceipt{}, fmt.Errorf("project ownership: insert target receipt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectReceipt{}, fmt.Errorf("project ownership: commit target receipt: %w", err)
	}
	return ProjectReceipt{
		RequestID: env.RequestID, ProjectID: env.ProjectID, NodeID: env.NodeID,
		RootID: env.RootID, Kind: env.Kind, PayloadHash: env.PayloadHash,
		ReceiptJSON: receiptJSON, AppliedAt: appliedAt,
	}, nil
}

func (s *TaskStore) ListProjectReceipts(ctx context.Context, projectID string) ([]ProjectReceipt, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT request_id, project_id, node_id, root_id, kind, payload_hash, receipt_json, applied_at
FROM project_target_receipts WHERE project_id = ? ORDER BY applied_at ASC, request_id ASC`,
		strings.TrimSpace(projectID))
	if err != nil {
		return nil, fmt.Errorf("project ownership: list target receipts: %w", err)
	}
	defer rows.Close()
	var out []ProjectReceipt
	for rows.Next() {
		var item ProjectReceipt
		var applied string
		if err := rows.Scan(&item.RequestID, &item.ProjectID, &item.NodeID, &item.RootID,
			&item.Kind, &item.PayloadHash, &item.ReceiptJSON, &applied); err != nil {
			return nil, fmt.Errorf("project ownership: scan target receipt: %w", err)
		}
		item.AppliedAt = parseProjectTime(applied)
		out = append(out, item)
	}
	return out, rows.Err()
}

func jsonMarshal(v any) (string, error) {
	var b strings.Builder
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	b.Write(raw)
	return b.String(), nil
}
