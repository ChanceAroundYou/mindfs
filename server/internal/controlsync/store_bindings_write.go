package controlsync

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// UpsertBinding 原样落地一条远端绑定记录，不跑冲突裁决。
// 只有 controller_binding 复制域的 Apply 能调用它；本地 claim 必须走 ClaimBinding。
func (s *Store) UpsertBinding(ctx context.Context, b Binding) error {
	if s == nil || s.db == nil {
		return errors.New("controlsync: store closed")
	}
	b.AccountID = strings.TrimSpace(b.AccountID)
	if !accountKeyPattern.MatchString(b.AccountID) {
		return fmt.Errorf("controlsync: invalid account id %q", b.AccountID)
	}
	if strings.TrimSpace(b.ControllerID) == "" {
		return errors.New("controlsync: controller_id required")
	}
	b.ControllerID = strings.TrimSpace(b.ControllerID)
	b.ControllerInstanceID = strings.TrimSpace(b.ControllerInstanceID)
	b.PreviousController = strings.TrimSpace(b.PreviousController)
	if b.Generation < 1 {
		b.Generation = 1
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = s.clock()()
	}
	b.LeaseExpiresAt = b.LeaseExpiresAt.UTC()
	b.UpdatedAt = b.UpdatedAt.UTC()
	if b.Generation >= MaxBindingGeneration {
		return fmt.Errorf("controlsync: binding generation out of range: %d", b.Generation)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("controlsync: upsert begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := scanBindingRow(tx.QueryRowContext(ctx,
		`SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at FROM controller_bindings WHERE account_id = ?`, b.AccountID))
	if err != nil && !errors.Is(err, ErrBindingNotFound) {
		return err
	}
	if err == nil {
		if b.Generation < current.Generation {
			return fmt.Errorf("%w: account=%s incoming=%d current=%d", ErrBindingStaleGeneration, b.AccountID, b.Generation, current.Generation)
		}
		if b.Generation == current.Generation && b.ControllerInstanceID != current.ControllerInstanceID &&
			s.clock()().UTC().Before(current.LeaseExpiresAt) {
			return fmt.Errorf("%w: account=%s owner=%s", ErrControllerConflict, b.AccountID, current.ControllerInstanceID)
		}
	}
	if _, err = tx.ExecContext(ctx, `
INSERT INTO controller_bindings(account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET
	controller_id = excluded.controller_id,
	controller_instance_id = excluded.controller_instance_id,
	generation = excluded.generation,
	lease_expires_at = excluded.lease_expires_at,
	previous_controller = excluded.previous_controller,
	updated_at = excluded.updated_at`,
		b.AccountID, b.ControllerID, b.ControllerInstanceID, b.Generation,
		formatBindingTime(b.LeaseExpiresAt), b.PreviousController,
		formatBindingTime(b.UpdatedAt)); err != nil {
		return fmt.Errorf("controlsync: upsert binding: %w", err)
	}
	return tx.Commit()
}

// DeleteBinding 处理墓碑。绑定没有本地 API 删除入口，只有复制域能调用。
func (s *Store) DeleteBinding(ctx context.Context, accountID string) error {
	if s == nil || s.db == nil {
		return errors.New("controlsync: store closed")
	}
	accountID = strings.TrimSpace(accountID)
	if !accountKeyPattern.MatchString(accountID) {
		return fmt.Errorf("controlsync: invalid account id %q", accountID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("controlsync: delete begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := scanBindingRow(tx.QueryRowContext(ctx,
		`SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at FROM controller_bindings WHERE account_id = ?`, accountID))
	if errors.Is(err, ErrBindingNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// 租约还在就不接受墓碑：远端 replica 落后一拍不能把主控的活绑定删掉。
	if s.clock()().UTC().Before(current.LeaseExpiresAt) {
		return fmt.Errorf("%w: account=%s until=%s", ErrBindingLeaseActive, accountID, formatBindingTime(current.LeaseExpiresAt))
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM controller_bindings WHERE account_id = ?`, accountID); err != nil {
		return fmt.Errorf("controlsync: delete binding: %w", err)
	}
	return tx.Commit()
}

// sameController 只认 controller_instance_id：controller_id 是展示用的稳定名，
// 谁都能在请求里填成别人的名字。同 id 不同 instance 属于冒用，必须按冲突处理。
func sameController(b Binding, req ClaimRequest) bool {
	return strings.TrimSpace(req.ControllerInstanceID) != "" &&
		b.ControllerInstanceID == strings.TrimSpace(req.ControllerInstanceID)
}

func newBinding(req ClaimRequest, generation int64, leaseUntil, now time.Time, previous string) Binding {
	return Binding{
		AccountID:            req.AccountID,
		ControllerID:         req.ControllerID,
		ControllerInstanceID: req.ControllerInstanceID,
		Generation:           generation,
		LeaseExpiresAt:       leaseUntil,
		PreviousController:   previous,
		UpdatedAt:            now,
	}
}

func maxBindingGeneration(a, b int64) int64 {
	if a > b {
		return a
	}
	if b > 0 {
		return b
	}
	return 1
}

func formatBindingTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseBindingTime(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// sortedBindings 让域的 Snapshot 与 API 的列表都用同一套稳定顺序。
func sortedBindings(bindings []Binding) []Binding {
	out := append([]Binding(nil), bindings...)
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out
}
