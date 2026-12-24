package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Submit 在本地 outbox 持久化待投递记录，不触达链路。同一请求号同载荷返回
// 原记录（created=false）；同一请求号异载荷返回 ErrProjectInboxConflict；
// 同一内容的新请求号保留为新 pending 记录。
func (d *ProjectDeliveryStore) Submit(ctx context.Context, req ProjectInboxRequest) (ProjectDeliveryRecord, bool, error) {
	normalized, hash, err := normalizeProjectInboxRequest(req)
	if err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	if err := d.ensureSchema(); err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	requestJSON, err := encodeProjectDeliveryRequest(normalized)
	if err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	now := d.clockNow()
	res, err := d.db.ExecContext(ctx, `
INSERT INTO project_delivery_outbox (
  request_id, root_id, project_id, session_key, task_id, payload_hash,
  request_json, state, attempts, receipt_json, last_error,
  created_at, updated_at, delivered_at
) VALUES (?,?,?,?,?,?,?,'pending',0,'','',?,?,'')
ON CONFLICT(request_id) DO NOTHING`,
		normalized.RequestID, normalized.Scope.RootID, normalized.Scope.ProjectID,
		normalized.Scope.SessionKey, normalized.Scope.TaskID, hash, requestJSON,
		formatProjectTime(now), formatProjectTime(now))
	if err != nil {
		return ProjectDeliveryRecord{}, false, fmt.Errorf("project delivery: insert outbox: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return ProjectDeliveryRecord{}, false, fmt.Errorf("project delivery: insert affected: %w", err)
	}
	if affected > 0 {
		return ProjectDeliveryRecord{
			RequestID: normalized.RequestID, Request: normalized,
			RootID: normalized.Scope.RootID, ProjectID: normalized.Scope.ProjectID,
			SessionKey: normalized.Scope.SessionKey, TaskID: normalized.Scope.TaskID,
			PayloadHash: hash, State: ProjectDeliveryPending, CreatedAt: now, UpdatedAt: now,
		}, true, nil
	}
	existing, err := d.loadRecord(ctx, normalized.RequestID)
	if err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	if existing.PayloadHash != hash {
		return ProjectDeliveryRecord{}, false, fmt.Errorf("%w: %s", ErrProjectInboxConflict, normalized.RequestID)
	}
	return existing, false, nil
}

func (d *ProjectDeliveryStore) GetRecord(ctx context.Context, requestID string) (ProjectDeliveryRecord, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectDeliveryRecord{}, projectInboxInvalid("request id required")
	}
	if err := d.ensureSchema(); err != nil {
		return ProjectDeliveryRecord{}, err
	}
	return d.loadRecord(ctx, requestID)
}

// ListRecords 按创建顺序列出 outbox 记录；rootID/state 留空不过滤。
func (d *ProjectDeliveryStore) ListRecords(ctx context.Context, rootID string, state ProjectDeliveryState) ([]ProjectDeliveryRecord, error) {
	if err := d.ensureSchema(); err != nil {
		return nil, err
	}
	if state != "" {
		switch state {
		case ProjectDeliveryPending, ProjectDeliveryDelivered, ProjectDeliveryUnknown:
		default:
			return nil, fmt.Errorf("%w: unknown delivery state %q", ErrProjectDeliveryInvalid, state)
		}
	}
	query := `SELECT ` + projectDeliveryColumns + ` FROM project_delivery_outbox WHERE 1=1`
	var args []any
	if rootID = strings.TrimSpace(rootID); rootID != "" {
		query += ` AND root_id=?`
		args = append(args, rootID)
	}
	if state != "" {
		query += ` AND state=?`
		args = append(args, string(state))
	}
	query += ` ORDER BY created_at ASC, request_id ASC`
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("project delivery: list records: %w", err)
	}
	defer rows.Close()
	var out []ProjectDeliveryRecord
	for rows.Next() {
		record, err := scanProjectDeliveryRecord(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("project delivery: scan record: %w", err)
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project delivery: iterate records: %w", err)
	}
	return out, nil
}

// Deliver 发送 pending 记录或返回已有收据。断网时不调用链路、不增加尝试次数，
// 保留 pending；重连后若链路支持查询收据，先查接收端收据，已有则直接采用、
// 不重传。已取回回执的记录重发不触达链路；unknown 记录拒绝自动重发。
func (d *ProjectDeliveryStore) Deliver(ctx context.Context, requestID string) (ProjectInboxReceipt, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectInboxReceipt{}, projectInboxInvalid("request id required")
	}
	if err := d.ensureSchema(); err != nil {
		return ProjectInboxReceipt{}, err
	}
	record, err := d.loadRecord(ctx, requestID)
	if err != nil {
		return ProjectInboxReceipt{}, err
	}
	switch record.State {
	case ProjectDeliveryDelivered:
		return record.Receipt, nil
	case ProjectDeliveryUnknown:
		return ProjectInboxReceipt{}, fmt.Errorf("%w: %s", ErrProjectDeliveryUnknown, requestID)
	case ProjectDeliveryPending:
	default:
		return ProjectInboxReceipt{}, fmt.Errorf("%w: %q", ErrProjectDeliveryInvalid, record.State)
	}
	if d.link == nil || !d.link.ProjectMessageLinkAvailable() {
		return ProjectInboxReceipt{}, fmt.Errorf("%w: %s", ErrProjectDeliveryUnavailable, requestID)
	}
	if lookup, ok := d.link.(ProjectDeliveryReceiptLink); ok {
		receipt, found, lookupErr := lookup.LookupProjectMessageReceipt(ctx, requestID)
		if lookupErr != nil {
			if errors.Is(lookupErr, ErrProjectDeliveryUnavailable) {
				return ProjectInboxReceipt{}, fmt.Errorf("%w: %s", ErrProjectDeliveryUnavailable, requestID)
			}
			return ProjectInboxReceipt{}, fmt.Errorf("project delivery: lookup before resend: %w", lookupErr)
		}
		if found {
			if !projectDeliveryReceiptMatches(record, receipt) {
				conflict := fmt.Errorf("%w: %s receipt payload mismatch", ErrProjectInboxConflict, requestID)
				if markErr := d.setUnknownReason(ctx, requestID, conflict.Error()); markErr != nil {
					return ProjectInboxReceipt{}, errors.Join(conflict, markErr)
				}
				return ProjectInboxReceipt{}, conflict
			}
			if err := d.persistDelivered(ctx, requestID, receipt, 0); err != nil {
				return ProjectInboxReceipt{}, err
			}
			return receipt, nil
		}
	}
	receipt, err := d.link.DeliverProjectMessage(ctx, record.Request)
	if err != nil {
		if errors.Is(err, ErrProjectInboxConflict) {
			if markErr := d.markUnknownAfterAttempt(ctx, requestID, err.Error()); markErr != nil {
				return ProjectInboxReceipt{}, errors.Join(err, markErr)
			}
			return ProjectInboxReceipt{}, err
		}
		if touchErr := d.touchPendingAttempt(ctx, requestID, err); touchErr != nil {
			return ProjectInboxReceipt{}, errors.Join(err, touchErr)
		}
		return ProjectInboxReceipt{}, err
	}
	if !projectDeliveryReceiptMatches(record, receipt) {
		conflict := fmt.Errorf("%w: %s receiver returned mismatched receipt", ErrProjectInboxConflict, requestID)
		if markErr := d.markUnknownAfterAttempt(ctx, requestID, conflict.Error()); markErr != nil {
			return ProjectInboxReceipt{}, errors.Join(conflict, markErr)
		}
		return ProjectInboxReceipt{}, conflict
	}
	if err := d.persistDelivered(ctx, requestID, receipt, 1); err != nil {
		return ProjectInboxReceipt{}, err
	}
	return receipt, nil
}

// RefreshReceipt 向接收端查询同一请求号的最新收据（例如已 consumed/processed
// 或 revoked），更新本地 outbox 记录后返回。供发送端等待方与 4a 回读使用。
func (d *ProjectDeliveryStore) RefreshReceipt(ctx context.Context, requestID string) (ProjectInboxReceipt, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectInboxReceipt{}, false, projectInboxInvalid("request id required")
	}
	if err := d.ensureSchema(); err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	record, err := d.loadRecord(ctx, requestID)
	if err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	if d.link == nil || !d.link.ProjectMessageLinkAvailable() {
		return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectDeliveryUnavailable, requestID)
	}
	lookup, ok := d.link.(ProjectDeliveryReceiptLink)
	if !ok {
		return ProjectInboxReceipt{}, false, ErrProjectDeliveryLookup
	}
	receipt, found, err := lookup.LookupProjectMessageReceipt(ctx, requestID)
	if err != nil {
		if errors.Is(err, ErrProjectDeliveryUnavailable) {
			return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectDeliveryUnavailable, requestID)
		}
		return ProjectInboxReceipt{}, false, fmt.Errorf("project delivery: refresh receipt: %w", err)
	}
	if !found {
		return ProjectInboxReceipt{}, false, nil
	}
	if !projectDeliveryReceiptMatches(record, receipt) {
		return ProjectInboxReceipt{}, false,
			fmt.Errorf("%w: %s refreshed receipt payload mismatch", ErrProjectInboxConflict, requestID)
	}
	if err := d.persistDelivered(ctx, requestID, receipt, 0); err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	return receipt, true, nil
}

// MarkUnknown 把未决记录标为 unknown，等待逐项核对；不触发任何重发。
func (d *ProjectDeliveryStore) MarkUnknown(ctx context.Context, requestID, reason string) (ProjectDeliveryRecord, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectDeliveryRecord{}, projectInboxInvalid("request id required")
	}
	if err := d.ensureSchema(); err != nil {
		return ProjectDeliveryRecord{}, err
	}
	record, err := d.loadRecord(ctx, requestID)
	if err != nil {
		return ProjectDeliveryRecord{}, err
	}
	if record.State == ProjectDeliveryDelivered {
		return ProjectDeliveryRecord{}, fmt.Errorf("%w: delivered record cannot become unknown", ErrProjectDeliveryInvalid)
	}
	if err := d.setUnknownReason(ctx, requestID, strings.TrimSpace(reason)); err != nil {
		return ProjectDeliveryRecord{}, err
	}
	return d.loadRecord(ctx, requestID)
}

// ReconcileUnknown 逐项核对 unknown 记录：链路在线且按请求号查到接收端收据时
// 采用原收据转为 delivered；查不到就保持 unknown，不重发也不平铺转用户待办。
func (d *ProjectDeliveryStore) ReconcileUnknown(ctx context.Context, requestID string) (ProjectDeliveryRecord, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectDeliveryRecord{}, false, projectInboxInvalid("request id required")
	}
	if err := d.ensureSchema(); err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	record, err := d.loadRecord(ctx, requestID)
	if err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	switch record.State {
	case ProjectDeliveryDelivered:
		return record, true, nil
	case ProjectDeliveryUnknown:
	case ProjectDeliveryPending:
		return record, false, nil
	default:
		return ProjectDeliveryRecord{}, false, fmt.Errorf("%w: %q", ErrProjectDeliveryInvalid, record.State)
	}
	if d.link == nil || !d.link.ProjectMessageLinkAvailable() {
		return record, false, fmt.Errorf("%w: %s", ErrProjectDeliveryUnavailable, requestID)
	}
	lookup, ok := d.link.(ProjectDeliveryReceiptLink)
	if !ok {
		return record, false, ErrProjectDeliveryLookup
	}
	receipt, found, err := lookup.LookupProjectMessageReceipt(ctx, requestID)
	if err != nil {
		if errors.Is(err, ErrProjectDeliveryUnavailable) {
			return record, false, fmt.Errorf("%w: %s", ErrProjectDeliveryUnavailable, requestID)
		}
		return record, false, fmt.Errorf("project delivery: reconcile unknown: %w", err)
	}
	if !found {
		return record, false, nil
	}
	if !projectDeliveryReceiptMatches(record, receipt) {
		conflict := fmt.Errorf("%w: %s reconciled receipt payload mismatch", ErrProjectInboxConflict, requestID)
		if markErr := d.setUnknownReason(ctx, requestID, conflict.Error()); markErr != nil {
			return record, false, errors.Join(conflict, markErr)
		}
		return record, false, conflict
	}
	if err := d.persistDelivered(ctx, requestID, receipt, 0); err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	updated, err := d.loadRecord(ctx, requestID)
	if err != nil {
		return ProjectDeliveryRecord{}, false, err
	}
	return updated, true, nil
}

// FlushPending 断点补发 pending 记录。链路不可达时不调用链路并保留全部 pending；
// 逐条沿用稳定请求号，冲突冻结 unknown 并继续处理其余记录。
func (d *ProjectDeliveryStore) FlushPending(ctx context.Context, rootID string) (ProjectDeliveryResult, error) {
	if err := d.ensureSchema(); err != nil {
		return ProjectDeliveryResult{}, err
	}
	pending, err := d.ListRecords(ctx, rootID, ProjectDeliveryPending)
	if err != nil {
		return ProjectDeliveryResult{}, err
	}
	if len(pending) == 0 {
		return ProjectDeliveryResult{}, nil
	}
	if d.link == nil || !d.link.ProjectMessageLinkAvailable() {
		return ProjectDeliveryResult{Pending: len(pending)},
			fmt.Errorf("%w: %d pending records kept", ErrProjectDeliveryUnavailable, len(pending))
	}
	var result ProjectDeliveryResult
	var errs []error
	for _, record := range pending {
		_, deliverErr := d.Deliver(ctx, record.RequestID)
		if deliverErr != nil {
			if errors.Is(deliverErr, ErrProjectInboxConflict) || errors.Is(deliverErr, ErrProjectDeliveryUnknown) {
				result.Unknown++
			} else {
				result.Pending++
			}
			errs = append(errs, deliverErr)
			continue
		}
		result.Delivered++
	}
	return result, errors.Join(errs...)
}

func (d *ProjectDeliveryStore) touchPendingAttempt(ctx context.Context, requestID string, cause error) error {
	now := formatProjectTime(d.clockNow())
	_, err := d.db.ExecContext(ctx, `
UPDATE project_delivery_outbox
SET attempts=attempts+1, state='pending', receipt_json='', last_error=?, updated_at=?, delivered_at=''
WHERE request_id=?`, cause.Error(), now, requestID)
	if err != nil {
		return fmt.Errorf("project delivery: touch pending attempt: %w", err)
	}
	return nil
}

func (d *ProjectDeliveryStore) setUnknownReason(ctx context.Context, requestID, reason string) error {
	now := formatProjectTime(d.clockNow())
	_, err := d.db.ExecContext(ctx, `
UPDATE project_delivery_outbox
SET state='unknown', last_error=?, updated_at=?
WHERE request_id=?`, reason, now, requestID)
	if err != nil {
		return fmt.Errorf("project delivery: mark unknown: %w", err)
	}
	return nil
}

func (d *ProjectDeliveryStore) markUnknownAfterAttempt(ctx context.Context, requestID, reason string) error {
	now := formatProjectTime(d.clockNow())
	_, err := d.db.ExecContext(ctx, `
UPDATE project_delivery_outbox
SET state='unknown', attempts=attempts+1, last_error=?, updated_at=?
WHERE request_id=?`, reason, now, requestID)
	if err != nil {
		return fmt.Errorf("project delivery: mark unknown after attempt: %w", err)
	}
	return nil
}

func projectDeliveryReceiptMatches(record ProjectDeliveryRecord, receipt ProjectInboxReceipt) bool {
	return receipt.RequestID == record.RequestID && receipt.PayloadHash == record.PayloadHash
}

func (d *ProjectDeliveryStore) persistDelivered(ctx context.Context, requestID string, receipt ProjectInboxReceipt, attemptsDelta int) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("project delivery: encode receipt: %w", err)
	}
	now := formatProjectTime(d.clockNow())
	_, err = d.db.ExecContext(ctx, `
UPDATE project_delivery_outbox
SET state='delivered', attempts=attempts+?, receipt_json=?, last_error='',
    updated_at=?, delivered_at=CASE WHEN delivered_at='' THEN ? ELSE delivered_at END
WHERE request_id=?`, attemptsDelta, string(raw), now, now, requestID)
	if err != nil {
		return fmt.Errorf("project delivery: persist delivered: %w", err)
	}
	return nil
}
