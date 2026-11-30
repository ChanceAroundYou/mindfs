package controlsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

var (
	ErrImportSnapshotNotEmpty = errors.New("controlsync: snapshot import target is not empty")
	ErrImportSnapshotHash     = errors.New("controlsync: snapshot hash mismatch")
	ErrImportSnapshotIdentity = errors.New("controlsync: snapshot import identity required")
)

// ImportSnapshotOptions 描述继任者自己的身份与交接提交时的 generation。
type ImportSnapshotOptions struct {
	SelfControllerID    string
	SelfInstanceID      string
	CommittedGeneration int64
	// Discard 明确允许覆盖目标库里已有的身份/数据；默认拒绝，避免误把一台
	// 正在服务的工作节点清空。
	Discard bool
}

// ImportSnapshot 在一次写事务里用快照给新主控播种：记录与 changes 从新 rev
// 开始（不重放旧 rev），绑定归到继任者，状态清掉旧 replica 来源。
// 返回播种后的权威水位（最后一条 rev）。
func (s *Store) ImportSnapshot(ctx context.Context, snap ControlPlaneSnapshot, opts ImportSnapshotOptions) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("controlsync: store closed")
	}
	if strings.TrimSpace(opts.SelfControllerID) == "" || strings.TrimSpace(opts.SelfInstanceID) == "" {
		return 0, fmt.Errorf("%w: controller and instance id required", ErrImportSnapshotIdentity)
	}
	if opts.CommittedGeneration < 1 {
		return 0, fmt.Errorf("%w: generation %d", ErrImportSnapshotIdentity, opts.CommittedGeneration)
	}
	if snap.SchemaVersion != SyncSchemaVersion {
		return 0, fmt.Errorf("%w: schema %d", ErrImportSnapshotHash, snap.SchemaVersion)
	}
	if snap.SnapshotHash == "" {
		return 0, fmt.Errorf("%w: missing hash", ErrImportSnapshotHash)
	}
	computed, err := SnapshotHash(snap)
	if err != nil {
		return 0, err
	}
	if computed != snap.SnapshotHash {
		return 0, fmt.Errorf("%w: got %s want %s", ErrImportSnapshotHash, snap.SnapshotHash, computed)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("controlsync: import snapshot begin: %w", err)
	}
	defer tx.Rollback()

	var importedHash string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(transfer_snapshot_hash, '') FROM state WHERE id = 1`).Scan(&importedHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("controlsync: read imported hash: %w", err)
	}
	if importedHash != "" && importedHash == snap.SnapshotHash {
		head, err := headRevIn(ctx, tx)
		if err != nil {
			return 0, err
		}
		return head, nil
	}

	notEmpty, err := importTargetNotEmpty(ctx, tx)
	if err != nil {
		return 0, err
	}
	if notEmpty && !opts.Discard {
		return 0, ErrImportSnapshotNotEmpty
	}
	if opts.Discard {
		for _, table := range []string{"records", "changes", "controller_bindings"} {
			if _, err = tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
				return 0, fmt.Errorf("controlsync: discard %s: %w", table, err)
			}
		}
	}
	// 这三张表是旧主控的本地派生状态，不属于快照内容：不论是否 Discard，
	// 播种都必须清掉。否则残留的 applied_changes 会把边缘随后推来的同
	// change_id 当成已应用而静默丢弃，pending/conflicts 会把旧操作带进新主控。
	for _, table := range []string{"applied_changes", "pending", "conflicts"} {
		if _, err = tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return 0, fmt.Errorf("controlsync: clear local state %s: %w", table, err)
		}
	}

	head, err := headRevIn(ctx, tx)
	if err != nil {
		return 0, err
	}
	var pruned int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(pruned_through_rev), 0) FROM state WHERE id = 1`).Scan(&pruned); err != nil {
		return 0, fmt.Errorf("controlsync: read pruned rev: %w", err)
	}
	rev := head
	if pruned > rev {
		rev = pruned
	}
	// 快照里的现存记录可能只有几条，但源端 changes 水位已经推进到 snap.HeadRev。
	// 继任者必须从源水位之后继续发号，否则新主控的 head 会倒退：未 reset 的
	// 消费者会把 base_rev > head 当成异常，也无法判断后续变化是否真的更新。
	if snap.HeadRev > rev {
		rev = snap.HeadRev
	}

	now := s.clock()().UTC()
	stamp := formatBindingTime(now)
	for _, item := range importRecords(snap) {
		if err = ValidateRecord(Record{Domain: item.domain, Key: item.rec.Key, Payload: item.rec.Payload}); err != nil {
			return 0, err
		}
		rev++
		updated := stamp
		if !item.rec.UpdatedAt.IsZero() {
			updated = formatBindingTime(item.rec.UpdatedAt)
		}
		if _, err = tx.ExecContext(ctx, `
INSERT INTO records(domain, key, rev, hash, payload, deleted, updated_at, origin)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, item.domain, item.rec.Key, rev, item.rec.Hash,
			[]byte(item.rec.Payload), boolInt(item.rec.Deleted), updated, item.rec.Origin); err != nil {
			return 0, fmt.Errorf("controlsync: import record %s/%s: %w", item.domain, item.rec.Key, err)
		}
		if _, err = tx.ExecContext(ctx, `
INSERT INTO changes(rev, domain, key, hash, payload, deleted, origin, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, rev, item.domain, item.rec.Key, item.rec.Hash,
			[]byte(item.rec.Payload), boolInt(item.rec.Deleted), item.rec.Origin, stamp); err != nil {
			return 0, fmt.Errorf("controlsync: import change %s/%s: %w", item.domain, item.rec.Key, err)
		}
	}

	for _, b := range snap.Bindings {
		if strings.TrimSpace(b.AccountID) == "" {
			return 0, fmt.Errorf("%w: binding has no account", ErrImportSnapshotIdentity)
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
			b.AccountID, opts.SelfControllerID, opts.SelfInstanceID, opts.CommittedGeneration,
			formatBindingTime(now.Add(DefaultBindingLeaseTTL)), b.ControllerID, stamp); err != nil {
			return 0, fmt.Errorf("controlsync: import binding %s: %w", b.AccountID, err)
		}
	}

	// 全量快照重建后，旧清理水位之下的 rev 区间已由播种记录替代，不再有缺口；
	// 留着它会让 base_rev=0 的边缘 adopt 时永远撞 ErrRetentionGap。
	// 发号阶段仍按旧水位取大，此处清零只收紧 prune 边界，不让 head 倒退。
	if _, err = tx.ExecContext(ctx, `
INSERT INTO state(id, instance_id, primary_instance_id, blocked_reason, mode, base_rev, transfer_snapshot_hash, last_error)
VALUES(1, ?, '', '', '', 0, ?, '')
ON CONFLICT(id) DO UPDATE SET
	instance_id = excluded.instance_id,
	primary_instance_id = '',
	blocked_reason = '',
	mode = '',
	base_rev = 0,
	transfer_snapshot_hash = excluded.transfer_snapshot_hash,
	last_error = '',
	pruned_through_rev = 0`, opts.SelfInstanceID, snap.SnapshotHash); err != nil {
		return 0, fmt.Errorf("controlsync: import state: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("controlsync: import snapshot commit: %w", err)
	}
	return rev, nil
}

type importRecord struct {
	domain string
	rec    Record
}

// importRecords 用域列表本身而不是 snapshot.users 的副本，避免同一条用户记录
// 被写两次；旧快照只有 users 字段时仍能导入。
func importRecords(snap ControlPlaneSnapshot) []importRecord {
	domains := map[string][]Record{}
	for domain, recs := range snap.Domains {
		domains[domain] = recs
	}
	if _, ok := domains[DomainUsers]; !ok && len(snap.Users) > 0 {
		domains[DomainUsers] = snap.Users
	}
	out := make([]importRecord, 0)
	for domain, recs := range domains {
		for _, rec := range recs {
			out = append(out, importRecord{domain: domain, rec: rec})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].domain != out[j].domain {
			return out[i].domain < out[j].domain
		}
		return out[i].rec.Key < out[j].rec.Key
	})
	return out
}

func importTargetNotEmpty(ctx context.Context, q claimQuerier) (bool, error) {
	var exists int
	err := q.QueryRowContext(ctx, `
SELECT EXISTS(
	SELECT 1 FROM records
	UNION ALL SELECT 1 FROM changes
	UNION ALL SELECT 1 FROM controller_bindings
	UNION ALL SELECT 1 FROM state WHERE id = 1 AND (instance_id <> '' OR primary_instance_id <> '')
)`).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("controlsync: import target probe: %w", err)
	}
	return exists == 1, nil
}
