package controlsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const bindingColumns = `account_id, controller_id, controller_instance_id, generation,
	lease_expires_at, previous_controller, updated_at`

const transferColumns = `id, from_controller_id, from_instance_id, to_controller_id,
	to_instance_id, target_role, account_ids, generation, state, snapshot_rev,
	error, created_at, updated_at, committed_at`

// CreateTransfer 校验来源绑定与继任者登记，然后原子地创建 quiesce 状态的交接。
// designate 与冻结都在这一步完成，不需要客户端发第二次请求。
func (s *Store) CreateTransfer(ctx context.Context, req TransferCreate) (Transfer, error) {
	if err := req.Validate(); err != nil {
		return Transfer{}, err
	}
	req.ToControllerID = strings.TrimSpace(req.ToControllerID)
	req.ToInstanceID = strings.TrimSpace(req.ToInstanceID)
	req.FromControllerID = strings.TrimSpace(req.FromControllerID)
	req.FromInstanceID = strings.TrimSpace(req.FromInstanceID)
	for i := range req.AccountIDs {
		req.AccountIDs[i] = strings.TrimSpace(req.AccountIDs[i])
	}
	registered, err := s.registeredTransferTarget(ctx, req.ToInstanceID, req.TargetRole)
	if err != nil {
		return Transfer{}, err
	}
	if !registered {
		return Transfer{}, fmt.Errorf("%w: instance=%s role=%s", ErrTransferTarget, req.ToInstanceID, req.TargetRole)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer create begin: %w", err)
	}
	defer tx.Rollback()

	// 交接一旦 commit 是进程级降级：未出现在 account_ids 里的账户也会被新主控
	// 接管，旧主控又已经停服。因此账户集合必须恰好等于 source instance 当前
	// 绑定的全部账户；子集和超集都在创建时拒绝，不能等到 commit 才发现。
	sourceAccounts, err := boundAccountsForInstance(ctx, tx, req.FromInstanceID)
	if err != nil {
		return Transfer{}, err
	}
	requestedAccounts := append([]string(nil), req.AccountIDs...)
	sort.Strings(requestedAccounts)
	if !slices.Equal(requestedAccounts, sourceAccounts) {
		return Transfer{}, fmt.Errorf("%w: account_ids must cover exactly all %d accounts bound to source instance", ErrTransferInvalidInput, len(sourceAccounts))
	}

	bindings := make([]Binding, 0, len(req.AccountIDs))
	for _, accountID := range req.AccountIDs {
		b, err := scanBindingRow(tx.QueryRowContext(ctx, `SELECT `+bindingColumns+` FROM controller_bindings WHERE account_id = ?`, accountID))
		if errors.Is(err, ErrBindingNotFound) {
			return Transfer{}, fmt.Errorf("%w: account=%s", ErrTransferAccount, accountID)
		}
		if err != nil {
			return Transfer{}, err
		}
		// instance 是身份的唯一权威（见 G-TL 修复）：只比 controller_id 会被冒用。
		if b.ControllerInstanceID != req.FromInstanceID ||
			(strings.TrimSpace(req.FromControllerID) != "" && b.ControllerID != req.FromControllerID) {
			return Transfer{}, fmt.Errorf("%w: account=%s instance=%s", ErrTransferAccount, accountID, b.ControllerInstanceID)
		}
		bindings = append(bindings, b)
	}

	rows, err := tx.QueryContext(ctx, `SELECT `+transferColumns+` FROM controller_transfers WHERE state IN ('quiesce','snapshot','standby')`)
	if err != nil {
		return Transfer{}, err
	}
	active, err := scanTransfers(rows)
	if err != nil {
		return Transfer{}, err
	}
	for _, old := range active {
		for _, accountID := range req.AccountIDs {
			if containsString(old.AccountIDs, accountID) {
				_ = tx.Rollback()
				return Transfer{}, fmt.Errorf("%w: account=%s already in transfer %s", ErrTransferConflict, accountID, old.ID)
			}
		}
	}

	generation := int64(0)
	for _, b := range bindings {
		if b.Generation > generation {
			generation = b.Generation
		}
	}
	id, err := newTransferID()
	if err != nil {
		return Transfer{}, err
	}
	now := formatBindingTime(s.clock()())
	accounts, err := json.Marshal(req.AccountIDs)
	if err != nil {
		return Transfer{}, err
	}
	tr := Transfer{
		ID:               id,
		FromControllerID: req.FromControllerID,
		FromInstanceID:   req.FromInstanceID,
		ToControllerID:   req.ToControllerID,
		ToInstanceID:     req.ToInstanceID,
		TargetRole:       req.TargetRole,
		AccountIDs:       append([]string(nil), req.AccountIDs...),
		Generation:       generation + 1,
		State:            TransferQuiesce,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO controller_transfers (`+transferColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		tr.ID, tr.FromControllerID, tr.FromInstanceID, tr.ToControllerID, tr.ToInstanceID,
		tr.TargetRole, string(accounts), tr.Generation, tr.State, tr.SnapshotRev, tr.Error,
		tr.CreatedAt, tr.UpdatedAt, tr.CommittedAt); err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer insert: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer commit: %w", err)
	}
	return tr, nil
}

// GetTransfer 按 id 读一次交接；没有记录返回 ErrTransferNotFound。
func (s *Store) GetTransfer(ctx context.Context, id string) (Transfer, error) {
	tr, err := scanTransfer(s.db.QueryRowContext(ctx, `SELECT `+transferColumns+` FROM controller_transfers WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Transfer{}, fmt.Errorf("%w: %s", ErrTransferNotFound, id)
	}
	return tr, err
}

// ListActiveTransfers 返回所有尚未 commit/abort 的交接，按创建时间排序。
func (s *Store) ListActiveTransfers(ctx context.Context) ([]Transfer, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+transferColumns+` FROM controller_transfers WHERE state IN ('quiesce','snapshot','standby') ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	return scanTransfers(rows)
}

// ActiveTransfersForInstance 判断一个 relay instance 是否是某次 active transfer 的继任者。
func (s *Store) ActiveTransfersForInstance(ctx context.Context, instanceID string) (bool, error) {
	trs, err := s.ListActiveTransfers(ctx)
	if err != nil {
		return false, err
	}
	for _, tr := range trs {
		if tr.ToInstanceID == instanceID {
			return true, nil
		}
	}
	return false, nil
}

// TransferTargetsInstance 同时兼容 commit 阶段的继任者：快照只在 commit 前开放，
// 因此这里只认 active transfer。
func (s *Store) TransferTargetsInstance(ctx context.Context, instanceID string) (bool, error) {
	return s.ActiveTransfersForInstance(ctx, instanceID)
}

// UpdateState 按状态机校验迁移；snapshotRev > 0 时同时记录快照水位。
func (s *Store) UpdateState(ctx context.Context, id string, state TransferState, snapshotRev int64) (Transfer, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer state begin: %w", err)
	}
	defer tx.Rollback()
	tr, err := scanTransfer(tx.QueryRowContext(ctx, `SELECT `+transferColumns+` FROM controller_transfers WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Transfer{}, fmt.Errorf("%w: %s", ErrTransferNotFound, id)
	}
	if err != nil {
		return Transfer{}, err
	}
	if !canTransitionTo(tr.State, state) {
		return Transfer{}, fmt.Errorf("%w: %s -> %s", ErrTransferState, tr.State, state)
	}
	if snapshotRev > 0 {
		tr.SnapshotRev = snapshotRev
	}
	tr.State = state
	tr.UpdatedAt = formatBindingTime(s.clock()())
	if _, err = tx.ExecContext(ctx, `UPDATE controller_transfers SET state = ?, snapshot_rev = ?, updated_at = ? WHERE id = ?`,
		tr.State, tr.SnapshotRev, tr.UpdatedAt, tr.ID); err != nil {
		return Transfer{}, err
	}
	if err = tx.Commit(); err != nil {
		return Transfer{}, err
	}
	return tr, nil
}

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

// RenewBinding 由当前 controller 定期调用：只续租自己的绑定。控制器 ID 或实例
// 不匹配一律返回 BindingConflictError，避免旧 controller 复活后延长他人的租约。
func (s *Store) RenewBinding(ctx context.Context, req ClaimRequest) (Binding, error) {
	if strings.TrimSpace(req.AccountID) == "" || strings.TrimSpace(req.ControllerID) == "" || strings.TrimSpace(req.ControllerInstanceID) == "" {
		return Binding{}, fmt.Errorf("%w: renew needs account, controller and instance id", ErrTransferInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, fmt.Errorf("controlsync: renew begin: %w", err)
	}
	defer tx.Rollback()
	b, err := scanBindingRow(tx.QueryRowContext(ctx, `SELECT `+bindingColumns+` FROM controller_bindings WHERE account_id = ?`, strings.TrimSpace(req.AccountID)))
	if errors.Is(err, ErrBindingNotFound) {
		return Binding{}, err
	}
	if err != nil {
		return Binding{}, err
	}
	// 旧库里 instance 为空的绑定不能靠展示名续租，必须重新 claim / 迁移。
	if b.ControllerInstanceID == "" || b.ControllerInstanceID != strings.TrimSpace(req.ControllerInstanceID) {
		return Binding{}, BindingConflictError{Binding: b}
	}
	now := s.clock()().UTC()
	b.LeaseExpiresAt = now.Add(req.ttl()).UTC()
	b.UpdatedAt = now
	if _, err = tx.ExecContext(ctx, `UPDATE controller_bindings SET lease_expires_at = ?, updated_at = ? WHERE account_id = ?`,
		formatBindingTime(b.LeaseExpiresAt), formatBindingTime(b.UpdatedAt), b.AccountID); err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return b, nil
}

func (s *Store) registeredTransferTarget(ctx context.Context, instanceID, role string) (bool, error) {
	return s.registeredTransferTargetIn(ctx, s.db, instanceID, role)
}

// registeredTransferTargetIn 用同一个 querier 做 create/commit 资格检查；commit
// 必须在自己的事务里复核，避免 create 之后凭据被吊销还能落主。
func (s *Store) registeredTransferTargetIn(ctx context.Context, q claimQuerier, instanceID, role string) (bool, error) {
	var edgeRevoked, edgeRole string
	edgeErr := q.QueryRowContext(ctx, `SELECT revoked_at, role FROM edges WHERE instance_id = ?`, instanceID).Scan(&edgeRevoked, &edgeRole)
	edgeOK := false
	edgeRowInvalid := false
	switch {
	case edgeErr == nil:
		// 旧库补列前没有 role，迁移后默认是 edge；空串按同样的兼容口径处理。
		edgeRole = strings.TrimSpace(edgeRole)
		if edgeRole == "" {
			edgeRole = "edge"
		}
		edgeOK = strings.TrimSpace(edgeRevoked) == "" && edgeRole == role
		edgeRowInvalid = !edgeOK
	case errors.Is(edgeErr, sql.ErrNoRows):
	default:
		return false, edgeErr
	}

	var tokenRole, tokenRevoked, tokenHash string
	tokenErr := q.QueryRowContext(ctx, `SELECT role, revoked_at, token_hash FROM relay_tokens WHERE instance_id = ?`, instanceID).Scan(&tokenRole, &tokenRevoked, &tokenHash)
	tokenOK := false
	switch {
	case tokenErr == nil:
		// 有记录就必须有效；吊销或角色不符不能被 edges 行遮过去。
		tokenOK = strings.TrimSpace(tokenRevoked) == "" && strings.TrimSpace(tokenHash) != "" && tokenRole == role
		if !tokenOK {
			return false, nil
		}
	case errors.Is(tokenErr, sql.ErrNoRows):
	default:
		return false, tokenErr
	}

	if role == "worker" {
		return tokenOK, nil
	}
	if edgeRowInvalid {
		return false, nil
	}
	return edgeOK || tokenOK, nil
}

func isCommittedState(state TransferState) bool {
	switch state {
	case TransferCommit, TransferDemote, TransferConverged:
		return true
	default:
		return false
	}
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func scanTransfer(row *sql.Row) (Transfer, error) {
	return scanTransferRow(row)
}

func scanTransfers(rows *sql.Rows) ([]Transfer, error) {
	defer rows.Close()
	var out []Transfer
	for rows.Next() {
		tr, err := scanTransferRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func scanTransferRow(row interface{ Scan(...any) error }) (Transfer, error) {
	var (
		tr        Transfer
		accounts  string
		state     string
		created   string
		updated   string
		committed string
	)
	err := row.Scan(&tr.ID, &tr.FromControllerID, &tr.FromInstanceID, &tr.ToControllerID,
		&tr.ToInstanceID, &tr.TargetRole, &accounts, &tr.Generation, &state, &tr.SnapshotRev,
		&tr.Error, &created, &updated, &committed)
	if err != nil {
		return Transfer{}, err
	}
	if err = json.Unmarshal([]byte(accounts), &tr.AccountIDs); err != nil {
		return Transfer{}, fmt.Errorf("controlsync: transfer accounts decode: %w", err)
	}
	tr.State = TransferState(state)
	tr.CreatedAt, tr.UpdatedAt, tr.CommittedAt = created, updated, committed
	return tr, nil
}

// boundAccountsForInstance 返回该 instance 当前持有的全部账户，排序后便于比较。
// 查询必须走同一个事务，避免创建交接时绑定集合正在变化。
func boundAccountsForInstance(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, instanceID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT account_id FROM controller_bindings WHERE controller_instance_id = ?`, instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(accounts)
	return accounts, nil
}

func scanBindingRow(row *sql.Row) (Binding, error) {
	var (
		b          Binding
		generation int64
		lease      string
		updated    string
	)
	err := row.Scan(&b.AccountID, &b.ControllerID, &b.ControllerInstanceID, &generation,
		&lease, &b.PreviousController, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, ErrBindingNotFound
	}
	if err != nil {
		return Binding{}, err
	}
	b.Generation = generation
	if t, err := parseBindingTime(lease); err == nil {
		b.LeaseExpiresAt = t
	}
	if t, err := parseBindingTime(updated); err == nil {
		b.UpdatedAt = t
	}
	return b, nil
}
