package app

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"

	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
)

// accountLister 只是 auth.Store.List() 的形状。用接口而非具体类型，测试可以
// 用一个假账户表钉住「每个账户恰好 claim 一次、冲突不阻断启动」。
type accountLister interface {
	List() []auth.PublicUser
}

// bindingConflictState 保存启动时被拒的 claim，供进程内诊断（以及后续状态页）读取。
// 冲突不阻断启动：控制面照常服务，但运维必须能看到「谁的绑定没拿到」。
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
	for _, user := range accounts.List() {
		accountID := strings.TrimSpace(user.ID)
		if accountID == "" {
			continue
		}
		req := identity
		req.AccountID = accountID
		binding, err := store.ClaimBinding(ctx, req)
		if err == nil {
			log.Printf("[control-sync] binding.claim account=%s controller=%s generation=%d",
				accountID, binding.ControllerID, binding.Generation)
			continue
		}
		var conflict controlsync.BindingConflictError
		if errors.As(err, &conflict) {
			state.record(conflict.Binding)
			log.Printf("[control-sync] binding.conflict account=%s owner=%s generation=%d — startup continues",
				accountID, conflict.Binding.ControllerID, conflict.Binding.Generation)
			continue
		}
		log.Printf("[control-sync] binding.claim.error account=%s err=%v", accountID, err)
	}
}

type bindingClaimer interface {
	ClaimBinding(ctx context.Context, req controlsync.ClaimRequest) (controlsync.Binding, error)
}
