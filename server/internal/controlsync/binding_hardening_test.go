package controlsync

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestBindingIdentityInstanceAgnosticToControllerName(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := bindingTestStore(t, now)
	var current = now
	store.SetClock(func() time.Time { return current })
	original := bindingReq("u_1", "home", "inst-home", 3)
	original.LeaseTTL = time.Hour
	if _, err := store.ClaimBinding(ctx, original); err != nil {
		t.Fatalf("claim: %v", err)
	}

	// 冒用：controller_id 抄成真值，instance 换成自己，generation 顶到边界。
	spoof := bindingReq("u_1", "home", "inst-attacker", 9)
	if _, err := store.ClaimBinding(ctx, spoof); !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("spoofed claim err = %v", err)
	}
	spoof.Takeover = true
	if _, err := store.ClaimBinding(ctx, spoof); !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("spoofed takeover with live lease err = %v", err)
	}
	owner, err := store.GetBinding(ctx, "u_1")
	if err != nil || owner.ControllerInstanceID != "inst-home" || owner.Generation != 3 {
		t.Fatalf("spoof changed binding: %+v, err = %v", owner, err)
	}

	// 租约过期后 takeover 合法，但仍不能让 generation 越过上限。
	current = current.Add(2 * time.Hour)
	valid := bindingReq("u_1", "new-home", "inst-new", math.MaxInt64-1)
	valid.Takeover = true
	if _, err := store.ClaimBinding(ctx, valid); err == nil {
		t.Fatal("generation at MaxInt64-1 must be rejected")
	}
	valid.Generation = math.MaxInt64 - 3
	b, err := store.ClaimBinding(ctx, valid)
	if err != nil || b.Generation != math.MaxInt64-2 || b.PreviousController != "home" {
		t.Fatalf("takeover binding = %+v, err = %v", b, err)
	}
}

func TestBindingLeaseBounds(t *testing.T) {
	ctx := context.Background()
	store := bindingTestStore(t, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	cases := []ClaimRequest{
		{AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst", LeaseTTLSeconds: -1},
		{AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst", LeaseTTLSeconds: math.MaxInt64},
		{AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst", LeaseTTL: -time.Second},
		{AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst", LeaseTTL: MaxBindingLeaseTTL + time.Second},
		{AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst", Generation: MaxBindingGeneration},
	}
	for i, req := range cases {
		if err := req.Validate(); err == nil {
			t.Errorf("case %d should be rejected: %+v", i, req)
		}
	}
	if _, err := store.RenewBinding(ctx, cases[0]); err == nil {
		t.Fatal("RenewBinding must validate lease bounds")
	}
}

func TestBatchClaimRollsBackOnConflict(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := bindingTestStore(t, now)
	if _, err := store.ClaimBinding(ctx, bindingReq("u_2", "other", "inst-other", 2)); err != nil {
		t.Fatalf("seed foreign binding: %v", err)
	}
	reqs := []ClaimRequest{
		bindingReq("u_1", "home", "inst-home", 1),
		bindingReq("u_2", "home", "inst-home", 1),
	}
	_, err := store.ClaimBindings(ctx, reqs)
	var batchErr BindingBatchError
	if !errors.As(err, &batchErr) || !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("batch err = %v", err)
	}
	if len(batchErr.Conflicts) != 1 || batchErr.Conflicts[0].AccountID != "u_2" {
		t.Fatalf("conflicts = %+v", batchErr.Conflicts)
	}
	if _, err = store.GetBinding(ctx, "u_1"); !errors.Is(err, ErrBindingNotFound) {
		t.Fatalf("batch claim left partial write: %v", err)
	}
	owner, err := store.GetBinding(ctx, "u_2")
	if err != nil || owner.ControllerInstanceID != "inst-other" {
		t.Fatalf("foreign binding changed: %+v, err = %v", owner, err)
	}
}

func TestUpsertBindingRejectsRegressionAndLiveForeignOverwrite(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := bindingTestStore(t, now)
	if _, err := store.ClaimBinding(ctx, bindingReq("u_1", "home", "inst-home", 3)); err != nil {
		t.Fatalf("claim: %v", err)
	}
	stale := Binding{AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst-home", Generation: 2, LeaseExpiresAt: now.Add(time.Hour)}
	if err := store.UpsertBinding(ctx, stale); !errors.Is(err, ErrBindingStaleGeneration) {
		t.Fatalf("stale upsert err = %v", err)
	}
	foreign := Binding{AccountID: "u_1", ControllerID: "other", ControllerInstanceID: "inst-other", Generation: 3, LeaseExpiresAt: now.Add(time.Hour)}
	if err := store.UpsertBinding(ctx, foreign); !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("live foreign upsert err = %v", err)
	}
	// 更高 generation 是合法交接，必须能同步到副本。
	advanced := foreign
	advanced.Generation = 4
	if err := store.UpsertBinding(ctx, advanced); err != nil {
		t.Fatalf("advanced upsert: %v", err)
	}
	got, err := store.GetBinding(ctx, "u_1")
	if err != nil || got.ControllerInstanceID != "inst-other" || got.Generation != 4 {
		t.Fatalf("after upsert = %+v, err = %v", got, err)
	}
}
