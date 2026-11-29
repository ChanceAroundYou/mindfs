package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/api"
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

func TestStartupClaimBatchIsAtomic(t *testing.T) {
	ctx := t.Context()
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err = store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err = store.ClaimBinding(ctx, controlsync.ClaimRequest{
		AccountID: "u_b", ControllerID: "other", ControllerInstanceID: "inst-other",
	}); err != nil {
		t.Fatalf("seed foreign binding: %v", err)
	}
	accounts := fakeAccountLister{users: []auth.PublicUser{{ID: "u_a"}, {ID: "u_b"}}}
	state := &bindingConflictState{}
	claimControllerBindings(ctx, store, accounts, state, controlsync.ClaimRequest{
		ControllerID: "home", ControllerInstanceID: "inst-home",
	})
	if _, err = store.GetBinding(ctx, "u_a"); !errors.Is(err, controlsync.ErrBindingNotFound) {
		t.Fatalf("batch claim left a partial write: %v", err)
	}
	if conflicts := state.snapshot(); len(conflicts) != 1 || conflicts[0].AccountID != "u_b" {
		t.Fatalf("conflicts = %+v", conflicts)
	}
}

func TestDemoteIfForeignBindings(t *testing.T) {
	ctx := t.Context()
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err = store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	guard := api.NewControllerTransferGuard()
	if demoteIfForeignBindings(ctx, store, guard, "home", "inst-home") {
		t.Fatal("empty binding table must not demote")
	}
	if _, err = store.ClaimBinding(ctx, controlsync.ClaimRequest{
		AccountID: "u_a", ControllerID: "other", ControllerInstanceID: "inst-other",
	}); err != nil {
		t.Fatalf("seed foreign binding: %v", err)
	}
	if !demoteIfForeignBindings(ctx, store, guard, "home", "inst-home") || !guard.Demoted() {
		t.Fatal("all-foreign bindings must demote local controller")
	}
	if demoteIfForeignBindings(ctx, store, guard, "other", "inst-other") {
		t.Fatal("owned binding must not demote")
	}
}

func TestBindingRenewalLoopStopsWithContext(t *testing.T) {
	ctx := t.Context()
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err = store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	initial := time.Now().UTC().Truncate(time.Second)
	store.SetClock(func() time.Time { return initial })
	claim := controlsync.ClaimRequest{
		AccountID: "u_a", ControllerID: "home", ControllerInstanceID: "inst-home", LeaseTTL: time.Second,
	}
	original, err := store.ClaimBinding(ctx, claim)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	renewCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- store.RunBindingRenewal(renewCtx, 5*time.Millisecond, 2*time.Second, "home", "inst-home")
	}()
	time.Sleep(40 * time.Millisecond)
	cancel()
	if err = <-done; err != nil {
		t.Fatalf("renewal loop: %v", err)
	}
	renewed, err := store.GetBinding(ctx, "u_a")
	if err != nil || !renewed.LeaseExpiresAt.After(original.LeaseExpiresAt) {
		t.Fatalf("renewed = %+v, err = %v", renewed, err)
	}
	// 换主后续约循环必须立刻退出，不能延长他人的租约。
	store.SetClock(func() time.Time { return initial.Add(10 * time.Second) })
	if _, err = store.ClaimBinding(ctx, controlsync.ClaimRequest{
		AccountID: "u_a", ControllerID: "other", ControllerInstanceID: "inst-other", Takeover: true,
	}); err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if err = store.RenewLoopBody(ctx, []string{"u_a"}, "home", "inst-home", time.Hour); !errors.Is(err, controlsync.ErrControllerConflict) {
		t.Fatalf("stale renewal err = %v", err)
	}
}

type staticBindingLister []controlsync.Binding

func (l staticBindingLister) ListBindings(context.Context) ([]controlsync.Binding, error) {
	return l, nil
}

func TestDemoteIfForeignBindingsUsesOnlyInstanceIdentity(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name             string
		controller, inst string
		bindingCtrl      string
		bindingInst      string
		wantDemote       bool
	}{
		{name: "same display name different instance", controller: "home", inst: "inst-home", bindingCtrl: "home", bindingInst: "inst-other", wantDemote: true},
		{name: "legacy empty instance must not be trusted", controller: "home", inst: "inst-home", bindingCtrl: "home", bindingInst: "", wantDemote: true},
		{name: "exact instance is ours", controller: "home", inst: "inst-home", bindingCtrl: "other", bindingInst: "inst-home", wantDemote: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := api.NewControllerTransferGuard()
			bindings := staticBindingLister{{
				AccountID: "u_1", ControllerID: tc.bindingCtrl, ControllerInstanceID: tc.bindingInst,
			}}
			got := demoteIfForeignBindings(ctx, bindings, guard, tc.controller, tc.inst)
			if got != tc.wantDemote {
				t.Fatalf("demote = %v want %v", got, tc.wantDemote)
			}
			if got != guard.Demoted() {
				t.Fatalf("guard demoted = %v want %v", guard.Demoted(), got)
			}
		})
	}
}
