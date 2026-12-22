package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DeliveryState is the durable outcome of a delivery accepted by a session.
// "started" is persisted before any turn-side effect; if the process dies
// before CompleteDelivery, a later duplicate must be treated as unknown rather
// than as a successful replay.
type DeliveryState string

const (
	DeliveryStateStarted   DeliveryState = "started"
	DeliveryStateCompleted DeliveryState = "completed"
	DeliveryStateUnknown   DeliveryState = "unknown"
)

// DeliveryDisposition tells the receiver what a ClaimDelivery call did.
type DeliveryDisposition string

const (
	DeliveryClaimed          DeliveryDisposition = "claimed"
	DeliveryAlreadyCompleted DeliveryDisposition = "already_completed"
	DeliveryOutcomeUnknown   DeliveryDisposition = "outcome_unknown"
)

// ErrDeliveryOutcomeUnknown marks a duplicate delivery whose earlier attempt
// may already have executed side effects. Callers must verify before retrying.
var ErrDeliveryOutcomeUnknown = errors.New("session delivery outcome unknown; verify the earlier turn before retrying")

// DeliveryOutcomeUnknownError carries the identity and last recorded failure
// of an ambiguous delivery. It unwraps to ErrDeliveryOutcomeUnknown.
type DeliveryOutcomeUnknownError struct {
	SessionKey string
	DeliveryID string
	State      DeliveryState
	LastError  string
}

func (e *DeliveryOutcomeUnknownError) Error() string {
	msg := fmt.Sprintf("session delivery %q in session %q is already accepted (state=%s); outcome unknown, verify the earlier turn before retrying",
		e.DeliveryID, e.SessionKey, e.State)
	if strings.TrimSpace(e.LastError) != "" {
		msg += ": " + strings.TrimSpace(e.LastError)
	}
	return msg
}

func (e *DeliveryOutcomeUnknownError) Unwrap() error {
	return ErrDeliveryOutcomeUnknown
}

// DeliveryRecord is the persisted delivery receipt used for diagnostics.
type DeliveryRecord struct {
	SessionKey string
	DeliveryID string
	State      DeliveryState
	LastError  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ClaimDelivery atomically claims (sessionKey, deliveryID). A completed claim
// is an idempotent replay. A started/unknown claim returns
// DeliveryOutcomeUnknown together with a *DeliveryOutcomeUnknownError; callers
// must not start another turn for that pair.
func (m *Manager) ClaimDelivery(ctx context.Context, sessionKey, deliveryID string) (DeliveryDisposition, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	deliveryID = strings.TrimSpace(deliveryID)
	if sessionKey == "" {
		return "", errors.New("session key required")
	}
	if deliveryID == "" {
		return "", errors.New("delivery id required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return "", err
	}
	now := m.now().UTC().Format(time.RFC3339Nano)
	result, err := db.ExecContext(ctx, insertDeliveryClaimSQL, sessionKey, deliveryID, now, now)
	if err != nil {
		return "", err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if affected == 1 {
		return DeliveryClaimed, nil
	}
	record, found, err := selectDeliveryUnsafe(ctx, db, sessionKey, deliveryID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("session delivery %q in session %q claim conflict without a receipt", deliveryID, sessionKey)
	}
	if record.State == DeliveryStateCompleted {
		return DeliveryAlreadyCompleted, nil
	}
	return DeliveryOutcomeUnknown, &DeliveryOutcomeUnknownError{
		SessionKey: sessionKey,
		DeliveryID: deliveryID,
		State:      record.State,
		LastError:  record.LastError,
	}
}

// CompleteDelivery records that the claimed delivery's turn finished normally.
func (m *Manager) CompleteDelivery(ctx context.Context, sessionKey, deliveryID string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	deliveryID = strings.TrimSpace(deliveryID)
	if sessionKey == "" {
		return errors.New("session key required")
	}
	if deliveryID == "" {
		return errors.New("delivery id required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return err
	}
	now := m.now().UTC().Format(time.RFC3339Nano)
	result, err := db.ExecContext(ctx, completeDeliverySQL, now, sessionKey, deliveryID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected > 0 {
		return nil
	}
	record, found, err := selectDeliveryUnsafe(ctx, db, sessionKey, deliveryID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("session delivery %q in session %q not claimed", deliveryID, sessionKey)
	}
	if record.State == DeliveryStateCompleted {
		return nil
	}
	return fmt.Errorf("session delivery %q in session %q cannot complete from state %q", deliveryID, sessionKey, record.State)
}

// MarkDeliveryOutcomeUnknown records a failed or interrupted delivery attempt.
// A completed receipt is never downgraded.
func (m *Manager) MarkDeliveryOutcomeUnknown(ctx context.Context, sessionKey, deliveryID, reason string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	deliveryID = strings.TrimSpace(deliveryID)
	if sessionKey == "" {
		return errors.New("session key required")
	}
	if deliveryID == "" {
		return errors.New("delivery id required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return err
	}
	now := m.now().UTC().Format(time.RFC3339Nano)
	result, err := db.ExecContext(ctx, markDeliveryUnknownSQL, strings.TrimSpace(reason), now, sessionKey, deliveryID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected > 0 {
		return nil
	}
	record, found, err := selectDeliveryUnsafe(ctx, db, sessionKey, deliveryID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("session delivery %q in session %q not claimed", deliveryID, sessionKey)
	}
	if record.State == DeliveryStateCompleted {
		return nil
	}
	return fmt.Errorf("session delivery %q in session %q unknown update affected no rows (state=%q)", deliveryID, sessionKey, record.State)
}

// GetDelivery returns the persisted receipt for a delivery, if any.
func (m *Manager) GetDelivery(ctx context.Context, sessionKey, deliveryID string) (DeliveryRecord, bool, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	deliveryID = strings.TrimSpace(deliveryID)
	if sessionKey == "" {
		return DeliveryRecord{}, false, errors.New("session key required")
	}
	if deliveryID == "" {
		return DeliveryRecord{}, false, errors.New("delivery id required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return DeliveryRecord{}, false, err
	}
	return selectDeliveryUnsafe(ctx, db, sessionKey, deliveryID)
}

func selectDeliveryUnsafe(ctx context.Context, db *sql.DB, sessionKey, deliveryID string) (DeliveryRecord, bool, error) {
	var (
		record     DeliveryRecord
		state      string
		createdRaw string
		updatedRaw string
	)
	err := db.QueryRowContext(ctx, selectDeliverySQL, sessionKey, deliveryID).
		Scan(&record.SessionKey, &record.DeliveryID, &state, &record.LastError, &createdRaw, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return DeliveryRecord{}, false, nil
	}
	if err != nil {
		return DeliveryRecord{}, false, err
	}
	record.State = DeliveryState(state)
	createdAt, err := time.Parse(time.RFC3339Nano, createdRaw)
	if err != nil {
		return DeliveryRecord{}, false, fmt.Errorf("parse delivery created_at: %w", err)
	}
	updatedAt, err := time.Parse(time.RFC3339Nano, updatedRaw)
	if err != nil {
		return DeliveryRecord{}, false, fmt.Errorf("parse delivery updated_at: %w", err)
	}
	record.CreatedAt = createdAt
	record.UpdatedAt = updatedAt
	return record, true, nil
}
