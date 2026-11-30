package app

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"

	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
)

// accountLister 只是 auth.Store.List() 的形状。用接口而非具体类型，测试可以
// 用一个假账户表钉住「每个账户恰好 claim 一次、冲突不阻断启动」。
type accountLister interface {
	List() []auth.PublicUser
}

// bindingConflictState 保存启动时被拒的 claim。冲突账户的权威控制面请求返回 409，
// 数据面照常；归属列表在 /api/control-plane/bindings 上可见。
type bindingConflictState struct {
	mu        sync.Mutex
	conflicts []controlsync.Binding
}

func (s *bindingConflictState) record(b controlsync.Binding) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflicts = append(s.conflicts, b)
}

func (s *bindingConflictState) snapshot() []controlsync.Binding {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]controlsync.Binding(nil), s.conflicts...)
}

// claimControllerBindings 在 controller 启动完成后把本机账户逐个绑到自己名下。
// worker / edge 不调用这个函数（它们不是权威控制面，不会在启动时抢绑定）。
func claimControllerBindings(ctx context.Context, store bindingClaimer, accounts accountLister, state *bindingConflictState, identity controlsync.ClaimRequest) {
	if store == nil || accounts == nil {
		return
	}
	var reqs []controlsync.ClaimRequest
	for _, user := range accounts.List() {
		accountID := strings.TrimSpace(user.ID)
		if accountID == "" {
			continue
		}
		req := identity
		req.AccountID = accountID
		reqs = append(reqs, req)
	}
	// 真 Store 必须整批事务提交；任一冲突都不留下部分写入。测试里的假
	// claimer 只实现单账户接口，保留逐条路径方便断言调用次数。
	if batch, ok := store.(interface {
		ClaimBindings(context.Context, []controlsync.ClaimRequest) ([]controlsync.Binding, error)
	}); ok {
		bindings, err := batch.ClaimBindings(ctx, reqs)
		if err == nil {
			for _, binding := range bindings {
				log.Printf("[control-sync] binding.claim account=%s controller=%s generation=%d",
					binding.AccountID, binding.ControllerID, binding.Generation)
			}
			return
		}
		var batchErr controlsync.BindingBatchError
		if errors.As(err, &batchErr) {
			for _, binding := range batchErr.Conflicts {
				state.record(binding)
				log.Printf("[control-sync] binding.conflict account=%s owner=%s generation=%d — control plane blocked",
					binding.AccountID, binding.ControllerInstanceID, binding.Generation)
			}
			return
		}
		log.Printf("[control-sync] binding.batch.error err=%v", err)
		return
	}
	for _, req := range reqs {
		binding, err := store.ClaimBinding(ctx, req)
		if err == nil {
			log.Printf("[control-sync] binding.claim account=%s controller=%s generation=%d",
				req.AccountID, binding.ControllerID, binding.Generation)
			continue
		}
		var conflict controlsync.BindingConflictError
		if errors.As(err, &conflict) {
			state.record(conflict.Binding)
			log.Printf("[control-sync] binding.conflict account=%s owner=%s generation=%d — control plane blocked",
				req.AccountID, conflict.Binding.ControllerInstanceID, conflict.Binding.Generation)
			continue
		}
		log.Printf("[control-sync] binding.claim.error account=%s err=%v", req.AccountID, err)
	}
}

type bindingClaimer interface {
	ClaimBinding(ctx context.Context, req controlsync.ClaimRequest) (controlsync.Binding, error)
}

type bindingLister interface {
	ListBindings(ctx context.Context) ([]controlsync.Binding, error)
}

// demoteIfForeignBindings 落实「重启后不得自动恢复权威」：claim 之后如果库里已有
// 绑定但全都归别的 controller，本机只保留数据面与 /local/api，控制面回 409。
func demoteIfForeignBindings(ctx context.Context, store bindingLister, guard *api.ControllerTransferGuard, controllerID, instanceID string) bool {
	if store == nil || guard == nil {
		return false
	}
	bindings, err := store.ListBindings(ctx)
	if err != nil || len(bindings) == 0 {
		return false
	}
	for _, b := range bindings {
		// 展示名可以重复，也不能给旧库的空 instance 兜底；身份只认非空精确 instance。
		if instanceID != "" && b.ControllerInstanceID == instanceID {
			return false
		}
	}
	guard.Demote("", controllerID, instanceID)
	return true
}

// startBindingRenewal 在 claim 成功后启动后台续租。调用方传的 ctx 取消即停；
// interval/ttl 可在测试里缩短，生产走 TTL 与 TTL/3。
func startBindingRenewal(ctx context.Context, store *controlsync.Store, opts *ControlSyncOptions, controllerID, instanceID string) {
	if store == nil || opts == nil {
		return
	}
	ttl := opts.BindingLeaseTTL
	if ttl <= 0 {
		ttl = controlsync.DefaultBindingLeaseTTL
	}
	interval := opts.BindingRenewInterval
	if interval <= 0 {
		interval = ttl / 3
	}
	go func() {
		if err := store.RunBindingRenewal(ctx, interval, ttl, controllerID, instanceID); err != nil {
			log.Printf("[control-sync] binding.renew.stopped err=%v", err)
		}
	}()
}
