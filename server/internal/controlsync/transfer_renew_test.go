package controlsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRenewBindingSameControllerOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := bindingTestStore(t, now)
	var current = now
	store.SetClock(func() time.Time { return current })
	req := bindingReq("u_1", "home", "inst-home", 0)
	req.LeaseTTL = time.Hour
	original, err := store.ClaimBinding(ctx, req)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	current = current.Add(10 * time.Minute)
	renewed, err := store.RenewBinding(ctx, req)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.LeaseExpiresAt.Equal(original.LeaseExpiresAt) || renewed.Generation != original.Generation {
		t.Fatalf("renew changed lease=%v generation=%d", renewed.LeaseExpiresAt, renewed.Generation)
	}
	foreign := bindingReq("u_1", "other", "inst-other", 0)
	if _, err = store.RenewBinding(ctx, foreign); !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("foreign renew err = %v", err)
	}
	owner, err := store.GetBinding(ctx, "u_1")
	if err != nil || owner.ControllerID != "home" {
		t.Fatalf("foreign renew must not change owner: %+v, err = %v", owner, err)
	}

	current = current.Add(10 * time.Minute)
	if err = store.RenewLoopBody(ctx, []string{"u_1"}, "home", "inst-home", time.Hour); err != nil {
		t.Fatalf("renew loop body: %v", err)
	}
	looped, err := store.GetBinding(ctx, "u_1")
	if err != nil || !looped.LeaseExpiresAt.After(renewed.LeaseExpiresAt) {
		t.Fatalf("loop lease = %v, err = %v", looped.LeaseExpiresAt, err)
	}
}

func TestTransferSameControllerIDDifferentInstanceAllowed(t *testing.T) {
	ctx := context.Background()
	store, _ := transferFixture(t, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	req := transferReq()
	req.ToControllerID = "home" // 展示名相同不再是自交接
	req.ToInstanceID = "worker-new"
	req.AccountIDs = []string{"u_1", "u_2"}
	tr, err := store.CreateTransfer(ctx, req)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if tr.ToInstanceID != "worker-new" {
		t.Fatalf("target instance = %q", tr.ToInstanceID)
	}
}

func TestRenewBindingRequiresExactInstance(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := bindingTestStore(t, fixed)
	lease := formatBindingTime(fixed.Add(time.Hour))
	if _, err := store.db.ExecContext(ctx, `INSERT INTO controller_bindings
		(account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at)
		VALUES (?,?,?,?,?,?,?)`, "u_legacy", "home", "", 1, lease, "", lease); err != nil {
		t.Fatalf("seed legacy binding: %v", err)
	}
	_, err := store.RenewBinding(ctx, ClaimRequest{
		AccountID: "u_legacy", ControllerID: "home", ControllerInstanceID: "home", LeaseTTL: time.Hour,
	})
	if !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("legacy instance renew err = %v want %v", err, ErrControllerConflict)
	}
	if _, err = store.RenewBinding(ctx, ClaimRequest{
		AccountID: "u_legacy", ControllerID: "home", ControllerInstanceID: "inst-home", LeaseTTL: time.Hour,
	}); !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("wrong instance renew err = %v want %v", err, ErrControllerConflict)
	}
}

func TestRenewLoopContinuesAfterOneAccountConflict(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store, _ := transferFixture(t, fixed)
	if _, err := store.db.ExecContext(ctx, `UPDATE controller_bindings SET controller_instance_id = ? WHERE account_id = ?`, "inst-other", "u_1"); err != nil {
		t.Fatalf("take over u_1: %v", err)
	}
	err := store.RenewLoopBody(ctx, []string{"u_1", "u_2"}, "home", "inst-home", time.Hour)
	if !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("renew loop err = %v want %v", err, ErrControllerConflict)
	}
	b, err := store.GetBinding(ctx, "u_2")
	if err != nil {
		t.Fatalf("binding u_2: %v", err)
	}
	if !b.LeaseExpiresAt.Equal(fixed.Add(time.Hour)) {
		t.Fatalf("u_2 lease = %v want %v", b.LeaseExpiresAt, fixed.Add(time.Hour))
	}
}

func TestRunBindingRenewalSurvivesAccountConflictUntilCancel(t *testing.T) {
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store, _ := transferFixture(t, fixed)
	if _, err := store.db.ExecContext(context.Background(), `UPDATE controller_bindings SET controller_instance_id = ? WHERE account_id = ?`, "inst-other", "u_1"); err != nil {
		t.Fatalf("take over u_1: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- store.RunBindingRenewal(ctx, 5*time.Millisecond, time.Hour, "home", "inst-home")
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := store.GetBinding(context.Background(), "u_2")
		if err == nil && b.LeaseExpiresAt.Equal(fixed.Add(time.Hour)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("u_2 was not renewed while u_1 conflicted: binding=%+v err=%v", b, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("renewal loop returned %v after cancel", err)
	}
}
