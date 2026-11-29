package controlsync

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// TransferHooks 把内存态的冻结/降级回调交给进程装配层。回调失败不会篡改
// 已提交的事务；交接事务成功后才调用，回调本身不做持久化。
type TransferHooks struct {
	OnCreate func(Transfer)
	OnAbort  func(Transfer)
	OnCommit func(Transfer)
	OnReady  func(Transfer)
}

// TransferManager 是交接状态机的唯一服务入口：API 不直接操作 store。
type TransferManager struct {
	store *Store
	hooks TransferHooks
}

func NewTransferManager(store *Store, hooks TransferHooks) *TransferManager {
	return &TransferManager{store: store, hooks: hooks}
}

func (m *TransferManager) Create(ctx context.Context, req TransferCreate) (Transfer, error) {
	tr, err := m.store.CreateTransfer(ctx, req)
	if err != nil {
		return Transfer{}, err
	}
	if m.hooks.OnCreate != nil {
		m.hooks.OnCreate(tr)
	}
	return tr, nil
}

func (m *TransferManager) Get(ctx context.Context, id string) (Transfer, error) {
	return m.store.GetTransfer(ctx, id)
}

func (m *TransferManager) ListActive(ctx context.Context) ([]Transfer, error) {
	return m.store.ListActiveTransfers(ctx)
}

// MarkSnapshot 记录继任者拉取快照的水位；快照端点自己只返回数据不改状态，
// 由调用方（测试/P4-B 的 staging 流程）显式推进。
func (m *TransferManager) MarkSnapshot(ctx context.Context, id string, rev int64) (Transfer, error) {
	return m.store.UpdateState(ctx, id, TransferSnapshot, rev)
}

func (m *TransferManager) Ready(ctx context.Context, id string) (Transfer, error) {
	tr, err := m.store.UpdateState(ctx, id, TransferStandby, 0)
	if err != nil {
		return Transfer{}, err
	}
	if m.hooks.OnReady != nil {
		m.hooks.OnReady(tr)
	}
	return tr, nil
}

func (m *TransferManager) Commit(ctx context.Context, id string) (Transfer, error) {
	tr, err := m.store.CommitTransfer(ctx, id)
	if err != nil {
		return Transfer{}, err
	}
	if m.hooks.OnCommit != nil {
		m.hooks.OnCommit(tr)
	}
	return tr, nil
}

func (m *TransferManager) Abort(ctx context.Context, id string, reason string) (Transfer, error) {
	tr, err := m.store.AbortTransfer(ctx, id, reason)
	if err != nil {
		return Transfer{}, err
	}
	if m.hooks.OnAbort != nil {
		m.hooks.OnAbort(tr)
	}
	return tr, nil
}

func (m *TransferManager) IsActiveTarget(ctx context.Context, instanceID string) bool {
	if m == nil || m.store == nil || instanceID == "" {
		return false
	}
	ok, err := m.store.ActiveTransfersForInstance(ctx, instanceID)
	return err == nil && ok
}

// ControlPlaneSnapshot 是 GET /api/control-sync/snapshot 的响应体。
// 载荷含 users 域的口令 hash，只在内存里构造并返回给通过鉴权的调用方。
type ControlPlaneSnapshot struct {
	SchemaVersion int                 `json:"schema_version"`
	Generation    int64               `json:"generation"`
	BaseRev       int64               `json:"base_rev"`
	Domains       map[string][]Record `json:"domains"`
	Users         []Record            `json:"users"`
	Bindings      []Binding           `json:"bindings"`
}

// Snapshot 按域名读出整份控制面副本。base_rev 只回显给继任者用于增量比较，
// 快照本身始终是全量；这样中途丢一拍变更也不会漏数据。
func (m *TransferManager) Snapshot(ctx context.Context, registry *Registry, baseRev int64) (ControlPlaneSnapshot, error) {
	if m == nil || m.store == nil {
		return ControlPlaneSnapshot{}, errors.New("controlsync: transfer manager has no store")
	}
	head, err := m.store.BaseRev(ctx)
	if err != nil {
		return ControlPlaneSnapshot{}, err
	}
	if baseRev < 0 {
		return ControlPlaneSnapshot{}, fmt.Errorf("%w: negative base_rev", ErrTransferInvalidInput)
	}
	if baseRev > head {
		return ControlPlaneSnapshot{}, fmt.Errorf("%w: base_rev %d > head %d", ErrTransferInvalidInput, baseRev, head)
	}
	bindings, err := m.store.ListBindings(ctx)
	if err != nil {
		return ControlPlaneSnapshot{}, err
	}
	bindings = sortedBindings(bindings)
	generation := int64(0)
	for _, b := range bindings {
		if b.Generation > generation {
			generation = b.Generation
		}
	}
	domains := map[string][]Record{}
	if registry != nil {
		for _, name := range registry.Names() {
			records, err := m.store.ListRecords(ctx, name)
			if err != nil {
				return ControlPlaneSnapshot{}, err
			}
			domains[name] = records
		}
	}
	return ControlPlaneSnapshot{
		SchemaVersion: SyncSchemaVersion,
		Generation:    generation,
		BaseRev:       baseRev,
		Domains:       domains,
		Users:         domains[DomainUsers],
		Bindings:      bindings,
	}, nil
}

// RenewLoopBody 是续约循环的单拍实现，便于用短 TTL 测试而不留后台 goroutine。
// 调用方负责 `go s.RunBindingRenewal(ctx, interval, ttl, ...)`。
func (s *Store) RenewLoopBody(ctx context.Context, accounts []string, controllerID, instanceID string, ttl time.Duration) error {
	for _, accountID := range accounts {
		req := ClaimRequest{
			AccountID: accountID, ControllerID: controllerID,
			ControllerInstanceID: instanceID, LeaseTTL: ttl,
		}
		if _, err := s.RenewBinding(ctx, req); err != nil {
			return fmt.Errorf("controlsync: renew account=%s: %w", accountID, err)
		}
	}
	return nil
}

// RenewOwnBindings 每拍重新读一次归属表，这样启动后新增的账户也会被续租。
func (s *Store) RenewOwnBindings(ctx context.Context, controllerID, instanceID string, ttl time.Duration) error {
	bindings, err := s.ListBindings(ctx)
	if err != nil {
		return err
	}
	var accounts []string
	for _, b := range bindings {
		if b.ControllerID == controllerID || (instanceID != "" && b.ControllerInstanceID == instanceID) {
			accounts = append(accounts, b.AccountID)
		}
	}
	if len(accounts) == 0 {
		return nil
	}
	return s.RenewLoopBody(ctx, accounts, controllerID, instanceID, ttl)
}

// RunBindingRenewal 按 TTL/3 周期续租；ctx 取消即停。它本身阻塞，启动方显式开 goroutine。
func (s *Store) RunBindingRenewal(ctx context.Context, interval time.Duration, ttl time.Duration, controllerID, instanceID string) error {
	if interval <= 0 {
		interval = DefaultBindingLeaseTTL / 3
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := s.RenewOwnBindings(ctx, controllerID, instanceID, ttl); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
}
