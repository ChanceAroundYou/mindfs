package app

import (
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
)

type fakeAccountLister struct {
	users []auth.PublicUser
}

func (f fakeAccountLister) List() []auth.PublicUser { return f.users }

func TestClaimControllerBindingsAtStartup(t *testing.T) {
	ctx := t.Context()
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return now })
	accounts := fakeAccountLister{users: []auth.PublicUser{
		{ID: "u_a", Username: "a"}, {ID: "u_b", Username: "b"},
	}}
	state := &bindingConflictState{}
	identity := controlsync.ClaimRequest{ControllerID: "home", ControllerInstanceID: "inst-a"}

	claimControllerBindings(ctx, store, accounts, state, identity)
	list, err := store.ListBindings(ctx)
	if err != nil || len(list) != 2 || list[0].Generation != 1 || list[1].Generation != 1 {
		t.Fatalf("启动 claim = %+v, err=%v", list, err)
	}
	// 重启（同身份）是幂等的，不能把 generation 越推越高。
	claimControllerBindings(ctx, store, accounts, state, identity)
	if list, _ = store.ListBindings(ctx); list[0].Generation != 1 {
		t.Fatalf("重启后 generation = %+v", list)
	}

	// 另一台 controller 启动时撞到有效租约：冲突记入进程状态，但不阻断启动。
	claimControllerBindings(ctx, store, accounts, state,
		controlsync.ClaimRequest{ControllerID: "hasee", ControllerInstanceID: "inst-b"})
	conflicts := state.snapshot()
	if len(conflicts) != 2 || conflicts[0].ControllerID != "home" {
		t.Fatalf("启动冲突状态 = %+v", conflicts)
	}
	list, _ = store.ListBindings(ctx)
	for _, b := range list {
		if b.ControllerID != "home" {
			t.Fatalf("冲突 Claim 改写了归属：%+v", list)
		}
	}

	// 租约过期后显式接管放行，状态里的旧记录不会被误当新冲突。
	now = now.Add(25 * time.Hour)
	store.SetClock(func() time.Time { return now })
	claimControllerBindings(ctx, store, accounts, state, controlsync.ClaimRequest{
		ControllerID: "hasee", ControllerInstanceID: "inst-b", Takeover: true,
	})
	list, err = store.ListBindings(ctx)
	if err != nil || len(list) != 2 || list[0].ControllerID != "hasee" || list[0].Generation != 2 {
		t.Fatalf("接管后绑定 = %+v, err=%v", list, err)
	}
}
