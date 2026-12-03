package controlsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// CommitTransfer 在单事务里校验 standby、推进 binding generation、刷新租约并把
// transfer 依次推进到 commit / demote。跨账户的 binding 更新不能只落一部分。
func (s *Store) CommitTransfer(ctx context.Context, id string) (Transfer, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer commit begin: %w", err)
	}
	defer tx.Rollback()
	tr, err := scanTransfer(tx.QueryRowContext(ctx, `SELECT `+transferColumns+` FROM controller_transfers WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Transfer{}, fmt.Errorf("%w: %s", ErrTransferNotFound, id)
	}
	if err != nil {
		return Transfer{}, err
	}
	if tr.State != TransferStandby {
		if isCommittedState(tr.State) {
			return Transfer{}, fmt.Errorf("%w: %s", ErrTransferCommitted, id)
		}
		return Transfer{}, fmt.Errorf("%w: %s -> commit", ErrTransferState, tr.State)
	}
	if !isCommittedState(tr.State) && tr.State != TransferAborted {
		// Create 之后到 commit 之前可能又有账户 claim 到源实例；commit 会进程级
		// 降级旧主控，漏掉任何一个账户都会留下无人续租的孤儿绑定。
		sourceAccounts, err := boundAccountsForInstance(ctx, tx, tr.FromInstanceID)
		if err != nil {
			return Transfer{}, err
		}
		requestedAccounts := append([]string(nil), tr.AccountIDs...)
		sort.Strings(requestedAccounts)
		if !slices.Equal(requestedAccounts, sourceAccounts) {
			return Transfer{}, fmt.Errorf("%w: account set changed since create; source=%v transfer=%v",
				ErrTransferConflict, sourceAccounts, requestedAccounts)
		}
	}
	qualified, err := s.registeredTransferTargetIn(ctx, tx, tr.ToInstanceID, tr.TargetRole)
	if err != nil {
		return Transfer{}, err
	}
	if !qualified {
		return Transfer{}, fmt.Errorf("%w: instance=%s role=%s", ErrTransferTarget, tr.ToInstanceID, tr.TargetRole)
	}
	now := s.clock()().UTC()
	leaseUntil := formatBindingTime(now.Add(DefaultBindingLeaseTTL))
	bindings := make([]Binding, 0, len(tr.AccountIDs))
	generation := tr.Generation
	for _, accountID := range tr.AccountIDs {
		b, err := scanBindingRow(tx.QueryRowContext(ctx, `SELECT `+bindingColumns+` FROM controller_bindings WHERE account_id = ?`, accountID))
		if errors.Is(err, ErrBindingNotFound) {
			return Transfer{}, fmt.Errorf("%w: account=%s", ErrTransferAccount, accountID)
		}
		if err != nil {
			return Transfer{}, err
		}
		// 旧 generation 的 claim 必须在 commit 时被挡住，否则就是两个 controller
		// 同时持有同一账户的权威。
		if b.ControllerInstanceID != tr.FromInstanceID {
			return Transfer{}, fmt.Errorf("%w: account=%s current=%s", ErrTransferConflict, accountID, b.ControllerInstanceID)
		}
		if b.Generation+1 > generation {
			generation = b.Generation + 1
		}
		bindings = append(bindings, b)
	}
	for _, b := range bindings {
		if _, err := tx.ExecContext(ctx, `UPDATE controller_bindings SET
			controller_id = ?, controller_instance_id = ?, generation = ?, lease_expires_at = ?,
			previous_controller = ?, updated_at = ? WHERE account_id = ?`,
			tr.ToControllerID, tr.ToInstanceID, generation, leaseUntil,
			tr.FromControllerID, formatBindingTime(now), b.AccountID); err != nil {
			return Transfer{}, err
		}
	}
	tr.Generation = generation
	tr.CommittedAt = formatBindingTime(now)
	tr.UpdatedAt = tr.CommittedAt
	tr.State = TransferDemote
	if _, err = tx.ExecContext(ctx,
		`UPDATE controller_transfers SET state = ?, generation = ?, committed_at = ?, updated_at = ? WHERE id = ?`,
		tr.State, tr.Generation, tr.CommittedAt, tr.UpdatedAt, tr.ID); err != nil {
		return Transfer{}, err
	}
	if err = tx.Commit(); err != nil {
		return Transfer{}, err
	}
	return tr, nil
}

// AbortTransfer 只在 commit 前有效；已经 commit 的交接需要人工回滚。
func (s *Store) AbortTransfer(ctx context.Context, id string, reason string) (Transfer, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer abort begin: %w", err)
	}
	defer tx.Rollback()
	tr, err := scanTransfer(tx.QueryRowContext(ctx, `SELECT `+transferColumns+` FROM controller_transfers WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Transfer{}, fmt.Errorf("%w: %s", ErrTransferNotFound, id)
	}
	if err != nil {
		return Transfer{}, err
	}
	if isCommittedState(tr.State) {
		return Transfer{}, fmt.Errorf("%w: %s", ErrTransferCommitted, id)
	}
	if tr.State == TransferAborted {
		return tr, nil
	}
	if !canTransitionTo(tr.State, TransferAborted) {
		return Transfer{}, fmt.Errorf("%w: %s -> aborted", ErrTransferState, tr.State)
	}
	tr.State = TransferAborted
	tr.Error = strings.TrimSpace(reason)
	tr.UpdatedAt = formatBindingTime(s.clock()())
	if _, err = tx.ExecContext(ctx, `UPDATE controller_transfers SET state = ?, error = ?, updated_at = ? WHERE id = ?`,
		tr.State, tr.Error, tr.UpdatedAt, tr.ID); err != nil {
		return Transfer{}, err
	}
	if err = tx.Commit(); err != nil {
		return Transfer{}, err
	}
	return tr, nil
}
