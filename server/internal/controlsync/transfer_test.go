package controlsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

func transferFixture(t *testing.T, now time.Time) (*Store, int64) {
	t.Helper()
	store := bindingTestStore(t, now)
	ctx := context.Background()
	for _, account := range []string{"u_1", "u_2"} {
		if _, err := store.ClaimBinding(ctx, bindingReq(account, "home", "inst-home", 0)); err != nil {
			t.Fatalf("claim %s: %v", account, err)
		}
	}
	if _, err := store.IssueRelayToken(ctx, "worker-new", "worker", "new worker", 2*time.Hour); err != nil {
		t.Fatalf("issue worker token: %v", err)
	}
	return store, now.Unix()
}

func transferReq() TransferCreate {
	return TransferCreate{
		ToControllerID: "worker-new", ToInstanceID: "worker-new", TargetRole: "worker",
		AccountIDs:       []string{"u_1", "u_2"},
		FromControllerID: "home", FromInstanceID: "inst-home",
	}
}

func TestTransferCreateValidationAndStateMachine(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store, _ := transferFixture(t, fixed)

	bad := transferReq()
	bad.ToInstanceID = bad.FromInstanceID
	bad.ToControllerID = bad.FromControllerID
	if _, err := store.CreateTransfer(ctx, bad); !errors.Is(err, ErrTransferTargetSelf) {
		t.Fatalf("self transfer err = %v", err)
	}
	bad = transferReq()
	bad.TargetRole = "controller"
	if _, err := store.CreateTransfer(ctx, bad); !errors.Is(err, ErrTransferInvalidInput) {
		t.Fatalf("bad role err = %v", err)
	}
	bad = transferReq()
	bad.ToInstanceID = "never-seen"
	if _, err := store.CreateTransfer(ctx, bad); !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("unregistered target err = %v", err)
	}
	bad = transferReq()
	bad.AccountIDs = []string{"u_missing"}
	if _, err := store.CreateTransfer(ctx, bad); !errors.Is(err, ErrTransferAccount) {
		t.Fatalf("unbound account err = %v", err)
	}

	tr, err := store.CreateTransfer(ctx, transferReq())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if tr.State != TransferQuiesce || tr.Generation != 2 || tr.CommittedAt != "" {
		t.Fatalf("created transfer = %+v", tr)
	}
	if _, err = store.CreateTransfer(ctx, transferReq()); !errors.Is(err, ErrTransferConflict) {
		t.Fatalf("overlapping transfer err = %v", err)
	}
	if _, err = store.GetTransfer(ctx, tr.ID); err != nil {
		t.Fatalf("get: %v", err)
	}
	active, err := store.ListActiveTransfers(ctx)
	if err != nil || len(active) != 1 || active[0].ID != tr.ID {
		t.Fatalf("active = %+v, err = %v", active, err)
	}
	if ok, err := store.ActiveTransfersForInstance(ctx, "worker-new"); err != nil || !ok {
		t.Fatalf("active target = %v, err = %v", ok, err)
	}

	if _, err = store.UpdateState(ctx, tr.ID, TransferCommit, 0); !errors.Is(err, ErrTransferState) {
		t.Fatalf("quiesce -> commit must fail: %v", err)
	}
	tr, err = store.UpdateState(ctx, tr.ID, TransferSnapshot, 42)
	if err != nil || tr.State != TransferSnapshot || tr.SnapshotRev != 42 {
		t.Fatalf("snapshot state = %+v, err = %v", tr, err)
	}
	tr, err = store.UpdateState(ctx, tr.ID, TransferStandby, 0)
	if err != nil || tr.State != TransferStandby {
		t.Fatalf("standby state = %+v, err = %v", tr, err)
	}
	if _, err = store.AbortTransfer(ctx, tr.ID, "changed mind"); err != nil {
		t.Fatalf("abort before commit: %v", err)
	}
	aborted, err := store.GetTransfer(ctx, tr.ID)
	if err != nil || aborted.State != TransferAborted || aborted.Error != "changed mind" {
		t.Fatalf("aborted = %+v, err = %v", aborted, err)
	}
	if active, err = store.ListActiveTransfers(ctx); err != nil || len(active) != 0 {
		t.Fatalf("active after abort = %+v, err = %v", active, err)
	}
	if _, err = store.AbortTransfer(ctx, tr.ID, "again"); err != nil {
		t.Fatalf("idempotent abort: %v", err)
	}
}

func TestTransferTargetRoleMustMatchRegisteredEdge(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, role, targetRole string
		setRole                bool
		wantErr                error
	}{
		{name: "worker row cannot be edge target", role: "worker", targetRole: "edge", setRole: true, wantErr: ErrTransferTarget},
		{name: "worker row can be worker target", role: "worker", targetRole: "worker", setRole: true},
		{name: "migrated edge row", role: "edge", targetRole: "edge"},
		{name: "legacy blank role means edge", role: "", targetRole: "edge", setRole: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := transferFixture(t, fixed)
			if _, err := store.ObserveEdge(ctx, "edge-instance", fixed); err != nil {
				t.Fatalf("observe edge: %v", err)
			}
			if tc.setRole {
				if _, err := store.db.ExecContext(ctx, `UPDATE edges SET role = ? WHERE instance_id = ?`, tc.role, "edge-instance"); err != nil {
					t.Fatalf("set edge role: %v", err)
				}
			}
			var storedRole string
			if err := store.db.QueryRowContext(ctx, `SELECT role FROM edges WHERE instance_id = ?`, "edge-instance").Scan(&storedRole); err != nil {
				t.Fatalf("read edge role: %v", err)
			}
			if storedRole != tc.role {
				t.Fatalf("stored role = %q want %q", storedRole, tc.role)
			}
			req := transferReq()
			req.ToInstanceID = "edge-instance"
			req.ToControllerID = "edge-instance"
			req.TargetRole = tc.targetRole
			req.AccountIDs = []string{"u_1"}
			_, err := store.CreateTransfer(ctx, req)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("create err = %v want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("create: %v", err)
			}
		})
	}
}

func TestTransferCommitUpdatesBindingsAndGeneration(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store, _ := transferFixture(t, fixed)
	tr, err := store.CreateTransfer(ctx, transferReq())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err = store.UpdateState(ctx, tr.ID, TransferStandby, 0); err != nil {
		t.Fatalf("ready: %v", err)
	}
	committed, err := store.CommitTransfer(ctx, tr.ID)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if committed.State != TransferDemote || committed.CommittedAt == "" || committed.Generation != 2 {
		t.Fatalf("committed = %+v", committed)
	}
	for _, account := range []string{"u_1", "u_2"} {
		b, err := store.GetBinding(ctx, account)
		if err != nil {
			t.Fatalf("binding %s: %v", account, err)
		}
		if b.ControllerID != "worker-new" || b.Generation != 2 || b.PreviousController != "home" {
			t.Fatalf("binding %s = %+v", account, b)
		}
		if !b.LeaseExpiresAt.Equal(fixed.Add(DefaultBindingLeaseTTL)) {
			t.Fatalf("lease %s = %v", account, b.LeaseExpiresAt)
		}
	}
	// 旧 controller 以旧 generation claim -> 冲突；新 controller 更高 generation -> 允许。
	old := bindingReq("u_1", "home", "inst-home", 1)
	if _, err = store.ClaimBinding(ctx, old); !errors.Is(err, ErrControllerConflict) {
		t.Fatalf("stale claim err = %v", err)
	}
	up := bindingReq("u_1", "worker-new", "worker-new", 5)
	b, err := store.ClaimBinding(ctx, up)
	if err != nil || b.Generation != 5 {
		t.Fatalf("new controller claim = %+v, err = %v", b, err)
	}
	if _, err = store.AbortTransfer(ctx, tr.ID, "too late"); !errors.Is(err, ErrTransferCommitted) {
		t.Fatalf("abort after commit err = %v", err)
	}
	if _, err = store.CommitTransfer(ctx, tr.ID); !errors.Is(err, ErrTransferCommitted) {
		t.Fatalf("double commit err = %v", err)
	}
}

func TestTransferCommitRejectsStaleSourceBinding(t *testing.T) {
	ctx := context.Background()
	store, _ := transferFixture(t, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	tr, err := store.CreateTransfer(ctx, transferReq())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err = store.UpdateState(ctx, tr.ID, TransferStandby, 0); err != nil {
		t.Fatalf("ready: %v", err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE controller_bindings SET controller_instance_id = 'inst-else' WHERE account_id = 'u_1'`); err != nil {
		t.Fatalf("simulate split brain: %v", err)
	}
	if _, err = store.CommitTransfer(ctx, tr.ID); !errors.Is(err, ErrTransferConflict) {
		t.Fatalf("commit with stale source err = %v", err)
	}
	active, err := store.ListActiveTransfers(ctx)
	if err != nil || len(active) != 1 || active[0].State != TransferStandby {
		t.Fatalf("failed commit must leave standby: %+v, err = %v", active, err)
	}
}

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
