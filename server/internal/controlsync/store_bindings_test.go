package controlsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

func bindingTestStore(t *testing.T, now time.Time) *Store {
	t.Helper()
	store := openTestStore(t)
	store.SetClock(func() time.Time { return now })
	return store
}

func bindingReq(account, controller, instance string, generation int64) ClaimRequest {
	return ClaimRequest{
		AccountID: account, ControllerID: controller,
		ControllerInstanceID: instance, Generation: generation,
	}
}

func TestClaimBindingLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	store := bindingTestStore(t, now)

	b, err := store.ClaimBinding(ctx, bindingReq("u_1", "home", "inst-a", 0))
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if b.Generation != 1 || !b.LeaseExpiresAt.Equal(now.Add(DefaultBindingLeaseTTL)) {
		t.Fatalf("first binding = %+v", b)
	}

	// 同一 controller（实例相同）幂等：generation 不倒退，也不记 previous。
	b, err = store.ClaimBinding(ctx, bindingReq("u_1", "home", "inst-a", 0))
	if err != nil {
		t.Fatalf("idempotent claim: %v", err)
	}
	if b.Generation != 1 || b.PreviousController != "" {
		t.Fatalf("idempotent binding = %+v", b)
	}
	b, err = store.ClaimBinding(ctx, bindingReq("u_1", "home", "inst-a", 5))
	if err != nil || b.Generation != 5 {
		t.Fatalf("generation floor: %+v %v", b, err)
	}

	// 不同 controller、未显式接管：409 且带当前持有者。
	_, err = store.ClaimBinding(ctx, bindingReq("u_1", "hasee", "inst-b", 9))
	var conflict BindingConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("conflict err = %v", err)
	}
	if conflict.Binding.ControllerID != "home" || conflict.Binding.Generation != 5 {
		t.Fatalf("conflict binding = %+v", conflict.Binding)
	}

	// 租约未过期，即使显式 takeover 也仍冲突。
	_, err = store.ClaimBinding(ctx, ClaimRequest{
		AccountID: "u_1", ControllerID: "hasee", ControllerInstanceID: "inst-b",
		Generation: 9, Takeover: true,
	})
	if !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("未过期租约被接管：%v", err)
	}

	// 推进时钟过租约，接管成功：generation 严格 +1，previous 是旧 controller。
	now = now.Add(DefaultBindingLeaseTTL + time.Second)
	store.SetClock(func() time.Time { return now })
	b, err = store.ClaimBinding(ctx, ClaimRequest{
		AccountID: "u_1", ControllerID: "hasee", ControllerInstanceID: "inst-b",
		Generation: 9, Takeover: true,
	})
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if b.Generation != 10 || b.PreviousController != "home" || b.ControllerID != "hasee" {
		t.Fatalf("takeover binding = %+v", b)
	}
	got, err := store.GetBinding(ctx, "u_1")
	if err != nil || got.Generation != 10 || got.PreviousController != "home" {
		t.Fatalf("stored binding = %+v, err=%v", got, err)
	}
	// 接管后旧 controller 再来：租约还是新的，必须继续冲突。
	_, err = store.ClaimBinding(ctx, ClaimRequest{
		AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst-a",
		Generation: 12, Takeover: true,
	})
	if !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("旧 controller 顶回了新租约：%v", err)
	}
}

func TestClaimBindingRejectsMissingFields(t *testing.T) {
	ctx := context.Background()
	store := bindingTestStore(t, time.Now())
	for _, req := range []ClaimRequest{
		{ControllerID: "home", ControllerInstanceID: "inst"},
		{AccountID: "u_1", ControllerInstanceID: "inst"},
		{AccountID: "u_1", ControllerID: "home"},
		{AccountID: "../escape", ControllerID: "home", ControllerInstanceID: "inst"},
	} {
		if _, err := store.ClaimBinding(ctx, req); err == nil {
			t.Fatalf("bad request accepted: %+v", req)
		}
	}
	if _, err := store.GetBinding(ctx, "u_missing"); !errors.Is(err, ErrBindingNotFound) {
		t.Fatalf("GetBinding(missing) = %v", err)
	}
}

func TestListBindingsSortedAndDelete(t *testing.T) {
	ctx := context.Background()
	store := bindingTestStore(t, time.Now())
	for _, account := range []string{"u_b", "u_a"} {
		if _, err := store.ClaimBinding(ctx, bindingReq(account, "home", "inst", 1)); err != nil {
			t.Fatalf("claim %s: %v", account, err)
		}
	}
	list, err := store.ListBindings(ctx)
	if err != nil || len(list) != 2 || list[0].AccountID != "u_a" || list[1].AccountID != "u_b" {
		t.Fatalf("ListBindings = %+v, err=%v", list, err)
	}
	if err := store.DeleteBinding(ctx, "u_a"); !errors.Is(err, ErrBindingLeaseActive) {
		t.Fatalf("DeleteBinding on live lease = %v, want ErrBindingLeaseActive", err)
	}
	store.SetClock(func() time.Time { return time.Now().Add(25 * time.Hour) })
	if err := store.DeleteBinding(ctx, "u_a"); err != nil {
		t.Fatalf("DeleteBinding after lease expiry: %v", err)
	}
	if _, err := store.GetBinding(ctx, "u_a"); !errors.Is(err, ErrBindingNotFound) {
		t.Fatalf("deleted binding still read: %v", err)
	}
}
