package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// DirectInterventionNotification 是 Router 唯一收到的干预信息：只有引用、身份、
// 委托代次和正文哈希，绝不包含 Worker 原文。
type DirectInterventionNotification struct {
	NotificationID string    `json:"notification_id"`
	InterventionID string    `json:"intervention_id"`
	RootID         string    `json:"root_id"`
	TaskID         string    `json:"task_id"`
	SessionKey     string    `json:"session_key"`
	RunflowID      string    `json:"runflow_id"`
	RunflowNodeID  string    `json:"runflow_node_id"`
	NodeID         string    `json:"node_id"`
	UserID         string    `json:"user_id"`
	Source         string    `json:"source"`
	Kind           string    `json:"kind"`
	BindingVersion int64     `json:"binding_version"`
	ExecutionGen   int64     `json:"execution_gen"`
	BodyHash       string    `json:"body_hash"`
	InputVersion   int64     `json:"input_version"`
	State          string    `json:"state"`
	CreatedAt      time.Time `json:"created_at"`
}

type DirectInterventionReceipt struct {
	NotificationID string    `json:"notification_id"`
	InterventionID string    `json:"intervention_id"`
	BodyHash       string    `json:"body_hash"`
	AppliedAt      time.Time `json:"applied_at"`
}

// ProjectInterventionRouterLink 是 3d 对 3c/主控的窄出站接口。
type ProjectInterventionRouterLink interface {
	ProjectInterventionLinkAvailable() bool
	DeliverProjectIntervention(ctx context.Context, notification DirectInterventionNotification) (DirectInterventionReceipt, error)
}

// ProjectInterventionReceiptLookup 可选：补发前先查接收端收据，避免重发。
type ProjectInterventionReceiptLookup interface {
	LookupProjectInterventionReceipt(ctx context.Context, notificationID string) (DirectInterventionReceipt, bool, error)
}

type DirectInterventionRouterRef struct {
	NotificationID   string
	InterventionID   string
	RootID           string
	TaskID           string
	SessionKey       string
	Kind             string
	State            string
	Notification     DirectInterventionNotification
	NotificationJSON string
	BodyHash         string
	Attempts         int
	Receipt          DirectInterventionReceipt
	ReceiptJSON      string
	LastError        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	DeliveredAt      time.Time
}

type DirectInterventionFlushResult struct {
	Delivered int
	Pending   int
}

var projectInterventionLinks sync.Map // *sql.DB -> ProjectInterventionRouterLink

var projectInterventionDeliverLocks sync.Map // notificationID -> *sync.Mutex

func lockProjectInterventionDelivery(notificationID string) func() {
	value, _ := projectInterventionDeliverLocks.LoadOrStore(notificationID, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func projectInterventionNotificationID(interventionID string) string {
	return "notif:" + interventionID
}

func (s *ProjectInterventionStore) ListRouterNotificationRefs(ctx context.Context, rootID string) ([]DirectInterventionRouterRef, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	query := `SELECT notification_id, intervention_id, root_id, task_id, session_key, kind,
state, payload_json, body_hash, attempts, receipt_json, last_error, created_at, updated_at, delivered_at
FROM project_intervention_router_refs`
	var args []any
	if rootID = strings.TrimSpace(rootID); rootID != "" {
		query += ` WHERE root_id=?`
		args = append(args, rootID)
	}
	query += ` ORDER BY created_at ASC, notification_id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("direct intervention: list router refs: %w", err)
	}
	defer rows.Close()
	var out []DirectInterventionRouterRef
	for rows.Next() {
		ref, err := scanDirectInterventionRouterRef(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("direct intervention: iterate router refs: %w", err)
	}
	return out, nil
}

func scanDirectInterventionRouterRef(rows *sql.Rows) (DirectInterventionRouterRef, error) {
	var ref DirectInterventionRouterRef
	var created, updated, delivered string
	if err := rows.Scan(&ref.NotificationID, &ref.InterventionID, &ref.RootID, &ref.TaskID,
		&ref.SessionKey, &ref.Kind, &ref.State, &ref.NotificationJSON, &ref.BodyHash,
		&ref.Attempts, &ref.ReceiptJSON, &ref.LastError, &created, &updated, &delivered); err != nil {
		return DirectInterventionRouterRef{}, fmt.Errorf("direct intervention: scan router ref: %w", err)
	}
	if err := json.Unmarshal([]byte(ref.NotificationJSON), &ref.Notification); err != nil {
		return DirectInterventionRouterRef{}, fmt.Errorf("direct intervention: decode router notification: %w", err)
	}
	if ref.ReceiptJSON != "" {
		if err := json.Unmarshal([]byte(ref.ReceiptJSON), &ref.Receipt); err != nil {
			return DirectInterventionRouterRef{}, fmt.Errorf("direct intervention: decode router receipt: %w", err)
		}
	}
	ref.CreatedAt = parseProjectTime(created)
	ref.UpdatedAt = parseProjectTime(updated)
	if delivered != "" {
		ref.DeliveredAt = parseProjectTime(delivered)
	}
	return ref, nil
}

func (s *ProjectInterventionStore) loadRouterNotificationRef(ctx context.Context, notificationID string) (DirectInterventionRouterRef, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT notification_id, intervention_id, root_id, task_id, session_key, kind,
state, payload_json, body_hash, attempts, receipt_json, last_error, created_at, updated_at, delivered_at
FROM project_intervention_router_refs WHERE notification_id=?`, notificationID)
	if err != nil {
		return DirectInterventionRouterRef{}, false, fmt.Errorf("direct intervention: load router ref: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return DirectInterventionRouterRef{}, false, err
		}
		return DirectInterventionRouterRef{}, false, nil
	}
	ref, err := scanDirectInterventionRouterRef(rows)
	return ref, err == nil, err
}

func validateDirectInterventionReceipt(ref DirectInterventionRouterRef, receipt DirectInterventionReceipt) error {
	if receipt.NotificationID != ref.NotificationID || receipt.InterventionID != ref.InterventionID ||
		receipt.BodyHash != ref.BodyHash {
		return fmt.Errorf("direct intervention: receipt mismatch for %s", ref.NotificationID)
	}
	return nil
}

// DeliverRouterNotification 投递单条通知并持久化回执；已投递直接返回原回执。
func (s *ProjectInterventionStore) DeliverRouterNotification(ctx context.Context, notificationID string) (DirectInterventionReceipt, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return DirectInterventionReceipt{}, err
	}
	notificationID = strings.TrimSpace(notificationID)
	if notificationID != "" {
		unlock := lockProjectInterventionDelivery(notificationID)
		defer unlock()
	}
	ref, found, err := s.loadRouterNotificationRef(ctx, notificationID)
	if err != nil {
		return DirectInterventionReceipt{}, err
	}
	if !found {
		return DirectInterventionReceipt{}, fmt.Errorf("%w: notification %s", ErrDirectInterventionNotFound, notificationID)
	}
	if ref.State == "delivered" {
		return ref.Receipt, nil
	}
	if s.link == nil || !s.link.ProjectInterventionLinkAvailable() {
		return DirectInterventionReceipt{}, fmt.Errorf("%w: notification %s", ErrDirectInterventionUnavailable, notificationID)
	}
	if lookup, ok := s.link.(ProjectInterventionReceiptLookup); ok && ref.Attempts > 0 {
		receipt, applied, lookupErr := lookup.LookupProjectInterventionReceipt(ctx, notificationID)
		if lookupErr == nil && applied {
			if err := validateDirectInterventionReceipt(ref, receipt); err != nil {
				return DirectInterventionReceipt{}, err
			}
			if err := s.persistDelivered(ctx, ref, receipt, false, ""); err != nil {
				return DirectInterventionReceipt{}, err
			}
			return receipt, nil
		}
		if lookupErr != nil {
			return DirectInterventionReceipt{}, fmt.Errorf("direct intervention: lookup receipt: %w", lookupErr)
		}
	}
	receipt, deliverErr := s.link.DeliverProjectIntervention(ctx, ref.Notification)
	if deliverErr != nil {
		if err := s.recordDeliveryFailure(ctx, ref, deliverErr.Error()); err != nil {
			return DirectInterventionReceipt{}, err
		}
		return DirectInterventionReceipt{}, fmt.Errorf("direct intervention: deliver notification %s: %w", notificationID, deliverErr)
	}
	if err := validateDirectInterventionReceipt(ref, receipt); err != nil {
		if persistErr := s.recordDeliveryFailure(ctx, ref, err.Error()); persistErr != nil {
			return DirectInterventionReceipt{}, persistErr
		}
		return DirectInterventionReceipt{}, err
	}
	if receipt.AppliedAt.IsZero() {
		receipt.AppliedAt = s.clockNow()
	}
	if err := s.persistDelivered(ctx, ref, receipt, true, ""); err != nil {
		return DirectInterventionReceipt{}, err
	}
	return receipt, nil
}

func (s *ProjectInterventionStore) recordDeliveryFailure(ctx context.Context, ref DirectInterventionRouterRef, reason string) error {
	now := formatProjectTime(s.clockNow())
	_, err := s.db.ExecContext(ctx, `
UPDATE project_intervention_router_refs
SET attempts=attempts+1, last_error=?, updated_at=?
WHERE notification_id=? AND state='pending'`, reason, now, ref.NotificationID)
	if err != nil {
		return fmt.Errorf("direct intervention: record delivery failure: %w", err)
	}
	return nil
}

func (s *ProjectInterventionStore) persistDelivered(ctx context.Context, ref DirectInterventionRouterRef, receipt DirectInterventionReceipt, countAttempt bool, reason string) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("direct intervention: encode receipt: %w", err)
	}
	now := formatProjectTime(s.clockNow())
	attempts := 0
	if countAttempt {
		attempts = 1
	}
	_, err = s.db.ExecContext(ctx, `
UPDATE project_intervention_router_refs
SET state='delivered', attempts=attempts+?, receipt_json=?, last_error=?, updated_at=?, delivered_at=?
WHERE notification_id=? AND state='pending'`, attempts, string(raw), reason, now, now, ref.NotificationID)
	if err != nil {
		return fmt.Errorf("direct intervention: persist delivered receipt: %w", err)
	}
	return nil
}

// FlushRouterNotifications 只补送该 root 下 pending 的 Router 通知。
// 链路离线时不投递、不增加 attempts；重连后每项只成功投递一次，重复调用安全。
func (s *ProjectInterventionStore) FlushRouterNotifications(ctx context.Context, rootID string) (DirectInterventionFlushResult, error) {
	refs, err := s.ListRouterNotificationRefs(ctx, rootID)
	if err != nil {
		return DirectInterventionFlushResult{}, err
	}
	var pending []DirectInterventionRouterRef
	for _, ref := range refs {
		if ref.State == "pending" {
			pending = append(pending, ref)
		}
	}
	result := DirectInterventionFlushResult{Pending: len(pending)}
	if len(pending) == 0 {
		return result, nil
	}
	if s.link == nil || !s.link.ProjectInterventionLinkAvailable() {
		return result, fmt.Errorf("%w: %d notifications pending", ErrDirectInterventionUnavailable, len(pending))
	}
	var errs []error
	for _, ref := range pending {
		if _, err := s.DeliverRouterNotification(ctx, ref.NotificationID); err != nil {
			errs = append(errs, err)
			continue
		}
		result.Delivered++
		result.Pending--
	}
	return result, errors.Join(errs...)
}
