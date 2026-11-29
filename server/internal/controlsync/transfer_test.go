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

func TestTransferMustCoverExactlyAllSourceAccounts(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store, _ := transferFixture(t, fixed)

	subset := transferReq()
	subset.AccountIDs = []string{"u_1"}
	if _, err := store.CreateTransfer(ctx, subset); !errors.Is(err, ErrTransferInvalidInput) {
		t.Fatalf("subset err = %v, want invalid input", err)
	}

	if _, err := store.ClaimBinding(ctx, bindingReq("u_3", "other", "inst-other", 0)); err != nil {
		t.Fatal(err)
	}
	superset := transferReq()
	superset.AccountIDs = []string{"u_1", "u_2", "u_3"}
	if _, err := store.CreateTransfer(ctx, superset); !errors.Is(err, ErrTransferInvalidInput) {
		t.Fatalf("superset err = %v, want invalid input", err)
	}

	full := transferReq()
	if tr, err := store.CreateTransfer(ctx, full); err != nil || len(tr.AccountIDs) != 2 {
		t.Fatalf("full create tr = %+v, err = %v", tr, err)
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
	if _, err := store.CreateTransfer(ctx, bad); !errors.Is(err, ErrTransferInvalidInput) {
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
		setRole, issueToken    bool
		wantErr                error
	}{
		{name: "worker row cannot be edge target", role: "worker", targetRole: "edge", setRole: true, wantErr: ErrTransferTarget},
		{name: "worker row needs a worker relay token", role: "worker", targetRole: "worker", setRole: true, wantErr: ErrTransferTarget},
		{name: "worker row with valid relay token", role: "worker", targetRole: "worker", setRole: true, issueToken: true},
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
			if tc.issueToken {
				if _, err := store.IssueRelayToken(ctx, "edge-instance", tc.targetRole, "target", time.Hour); err != nil {
					t.Fatalf("issue relay token: %v", err)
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
			req.AccountIDs = []string{"u_1", "u_2"}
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

func TestTransferCommitRechecksFullAccountCoverage(t *testing.T) {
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
	// Create 之后、Commit 之前新账户 claim 到源实例：不能只交接 Create 时那两份，
	// 否则 u_3 会留在已降级旧主控名下成为孤儿。
	lease := formatBindingTime(fixed.Add(DefaultBindingLeaseTTL))
	if _, err = store.db.ExecContext(ctx, `INSERT INTO controller_bindings
		(account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at)
		VALUES (?,?,?,?,?,?,?)`, "u_3", "home", "inst-home", 1, lease, "", lease); err != nil {
		t.Fatalf("seed late binding: %v", err)
	}
	if _, err = store.CommitTransfer(ctx, tr.ID); !errors.Is(err, ErrTransferConflict) {
		t.Fatalf("commit with late account = %v, want conflict", err)
	}
	still, err := store.GetTransfer(ctx, tr.ID)
	if err != nil || still.State != TransferStandby || still.Generation != 2 {
		t.Fatalf("failed commit changed transfer: %+v err=%v", still, err)
	}
	if b, err := store.GetBinding(ctx, "u_1"); err != nil || b.ControllerInstanceID != "inst-home" || b.Generation != 1 {
		t.Fatalf("failed commit changed binding: %+v err=%v", b, err)
	}

	// 显式移除新增绑定后原 transfer 可重试 commit，不需要重建。
	if _, err = store.db.ExecContext(ctx, `DELETE FROM controller_bindings WHERE account_id = 'u_3'`); err != nil {
		t.Fatal(err)
	}
	committed, err := store.CommitTransfer(ctx, tr.ID)
	if err != nil || !isCommittedState(committed.State) {
		t.Fatalf("retry commit = %+v, err = %v", committed, err)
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

func TestTransferTargetCredentialsMustStayValid(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, target, role string
		issue, revoke      bool
		wantErr            error
	}{
		{name: "worker with valid relay token", target: "cred-target", role: "worker", issue: true},
		{name: "worker without relay token", target: "cred-target", role: "worker", wantErr: ErrTransferTarget},
		{name: "revoked relay token", target: "cred-target", role: "worker", issue: true, revoke: true, wantErr: ErrTransferTarget},
		{name: "legacy edge without relay token", target: "legacy-edge", role: "edge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := transferFixture(t, fixed)
			if tc.target == "legacy-edge" {
				if _, err := store.ObserveEdge(ctx, tc.target, fixed); err != nil {
					t.Fatalf("observe edge: %v", err)
				}
			}
			if tc.issue {
				if _, err := store.IssueRelayToken(ctx, tc.target, tc.role, "target", time.Hour); err != nil {
					t.Fatalf("issue token: %v", err)
				}
			}
			if tc.revoke {
				if ok, err := store.RevokeRelayToken(ctx, tc.target); err != nil || !ok {
					t.Fatalf("revoke token ok=%v err=%v", ok, err)
				}
			}
			req := transferReq()
			req.ToInstanceID, req.ToControllerID, req.TargetRole = tc.target, tc.target, tc.role
			req.AccountIDs = []string{"u_1", "u_2"}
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

func TestTransferCommitRechecksTargetCredentials(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store, _ := transferFixture(t, fixed)
	if _, err := store.IssueRelayToken(ctx, "cred-target", "worker", "target", time.Hour); err != nil {
		t.Fatalf("issue token: %v", err)
	}
	req := transferReq()
	req.ToInstanceID, req.ToControllerID = "cred-target", "cred-target"
	req.AccountIDs = []string{"u_1", "u_2"}
	tr, err := store.CreateTransfer(ctx, req)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err = store.UpdateState(ctx, tr.ID, TransferStandby, 0); err != nil {
		t.Fatalf("ready: %v", err)
	}
	if ok, err := store.RevokeRelayToken(ctx, "cred-target"); err != nil || !ok {
		t.Fatalf("revoke token ok=%v err=%v", ok, err)
	}
	if _, err = store.CommitTransfer(ctx, tr.ID); !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("commit err = %v want %v", err, ErrTransferTarget)
	}
	b, err := store.GetBinding(ctx, "u_1")
	if err != nil {
		t.Fatalf("binding after rejected commit: %v", err)
	}
	if b.ControllerInstanceID != "inst-home" || b.Generation != 1 {
		t.Fatalf("binding changed after rejected commit: %+v", b)
	}
}

type snapshotStubDomain string

func (d snapshotStubDomain) Name() string { return string(d) }
func (d snapshotStubDomain) Snapshot(context.Context) ([]Record, error) {
	return nil, nil
}
func (d snapshotStubDomain) Apply(context.Context, Record) error { return nil }

func TestSnapshotUsesSingleConsistentSQLiteView(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	registry, err := NewRegistry(snapshotStubDomain("nodes"), snapshotStubDomain("preferences"))
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	m := NewTransferManager(store, TransferHooks{})

	stable, err := m.Snapshot(ctx, registry, 0)
	if err != nil {
		t.Fatalf("stable snapshot: %v", err)
	}
	hash, err := SnapshotHash(stable)
	if err != nil {
		t.Fatalf("snapshot hash: %v", err)
	}
	if hash != stable.SnapshotHash || hash == "" {
		t.Fatalf("snapshot hash = %q want %q", stable.SnapshotHash, hash)
	}
	changed := stable
	changed.HeadRev++
	other, err := SnapshotHash(changed)
	if err != nil || other == hash {
		t.Fatalf("changed hash = %q err = %v want different from %q", other, err, hash)
	}
	if stable.BaseRev != 0 || len(stable.Domains) != 2 {
		t.Fatalf("stable snapshot = %+v", stable)
	}

	var injectedErr error
	injected := false
	m.afterDomainHook = func(domain string) {
		if domain != "nodes" || injected {
			return
		}
		injected = true
		_, injectedErr = store.ApplyPushedChange(ctx, PushedRecord{
			ChangeID: "during-snapshot", Domain: "preferences", Key: "leaked",
			Payload: []byte(`{"v":1}`), Origin: "test",
		})
	}
	snap, err := m.Snapshot(ctx, registry, 0)
	if err != nil {
		t.Fatalf("snapshot with concurrent capture: %v", err)
	}
	if injectedErr != nil {
		t.Fatalf("inject capture: %v", injectedErr)
	}
	if !injected {
		t.Fatal("afterDomainHook was never called")
	}
	for _, rec := range snap.Domains["preferences"] {
		if rec.Key == "leaked" {
			t.Fatal("concurrent capture leaked into snapshot")
		}
	}
	if snap.BaseRev != 0 {
		t.Fatalf("snapshot base_rev = %d want 0", snap.BaseRev)
	}
	head, err := store.HeadRev(ctx)
	if err != nil {
		t.Fatalf("head after capture: %v", err)
	}
	if head < 1 {
		t.Fatalf("head = %d, injected capture should have advanced it", head)
	}
}
