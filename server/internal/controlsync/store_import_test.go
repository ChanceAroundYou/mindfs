package controlsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

func importTestSnapshot(t *testing.T, suffix string) ControlPlaneSnapshot {
	t.Helper()
	snap := ControlPlaneSnapshot{
		SchemaVersion: SyncSchemaVersion,
		Generation:    5,
		BaseRev:       0,
		HeadRev:       0,
		Domains: map[string][]Record{
			"nodes": {{
				Domain: "nodes", Key: "n1" + suffix, Hash: "h-nodes", Payload: []byte(`{"name":"n1"}`), Origin: "old-primary",
			}},
			DomainUsers: {{
				Domain: DomainUsers, Key: "admin", Hash: "h-user", Payload: []byte(`{"name":"admin"}`), Origin: "old-primary",
			}},
		},
		Bindings: []Binding{{
			AccountID: "u_1", ControllerID: "old-home", ControllerInstanceID: "old-inst",
			Generation: 1, PreviousController: "",
		}},
	}
	hash, err := SnapshotHash(snap)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	snap.SnapshotHash = hash
	return snap
}

func TestImportSnapshotSeedsChangesAndBindings(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	snap := importTestSnapshot(t, "")
	head, err := store.ImportSnapshot(ctx, snap, ImportSnapshotOptions{
		SelfControllerID: "new-home", SelfInstanceID: "inst-new", CommittedGeneration: 5,
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if head != 2 {
		t.Fatalf("head = %d want 2", head)
	}
	for _, domain := range []string{"nodes", DomainUsers} {
		records, err := store.ListRecords(ctx, domain)
		if err != nil || len(records) != 1 {
			t.Fatalf("records %s = %+v err = %v", domain, records, err)
		}
	}
	wantRev := int64(1)
	rows, err := store.db.QueryContext(ctx, `SELECT rev, domain, key, hash, origin FROM changes ORDER BY rev`)
	if err != nil {
		t.Fatalf("changes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rev int64
		var domain, key, hash, origin string
		if err = rows.Scan(&rev, &domain, &key, &hash, &origin); err != nil {
			t.Fatalf("scan change: %v", err)
		}
		if rev != wantRev || origin != "old-primary" || hash == "" {
			t.Fatalf("change = %d %s %s %s want rev %d with origin/hash", rev, domain, key, origin, wantRev)
		}
		wantRev++
	}
	if wantRev != 3 {
		t.Fatalf("change count = %d want 2", wantRev-1)
	}

	b, err := store.GetBinding(ctx, "u_1")
	if err != nil {
		t.Fatalf("binding: %v", err)
	}
	if b.ControllerID != "new-home" || b.ControllerInstanceID != "inst-new" || b.Generation != 5 || b.PreviousController != "old-home" {
		t.Fatalf("binding = %+v", b)
	}
	var instanceID, primary, mode string
	var baseRev int64
	var importedHash string
	if err = store.db.QueryRowContext(ctx, `SELECT instance_id, primary_instance_id, mode, base_rev, transfer_snapshot_hash FROM state WHERE id = 1`).Scan(&instanceID, &primary, &mode, &baseRev, &importedHash); err != nil {
		t.Fatalf("state: %v", err)
	}
	if instanceID != "inst-new" || primary != "" || mode != "" || baseRev != 0 || importedHash != snap.SnapshotHash {
		t.Fatalf("state = %q %q %q %d %q", instanceID, primary, mode, baseRev, importedHash)
	}
}

func TestImportSnapshotContinuesSourceHeadRev(t *testing.T) {
	ctx := context.Background()
	snap := importTestSnapshot(t, "-high")
	snap.HeadRev = 1000
	snap.Domains["preferences"] = []Record{{
		Domain: "preferences", Key: "theme", Hash: "h-theme", Payload: []byte(`{"dark":true}`), Origin: "old-primary",
	}}
	hash, err := SnapshotHash(snap)
	if err != nil {
		t.Fatal(err)
	}
	snap.SnapshotHash = hash

	store := openTestStore(t)
	head, err := store.ImportSnapshot(ctx, snap, ImportSnapshotOptions{
		SelfControllerID: "new-home", SelfInstanceID: "inst-new", CommittedGeneration: 5,
	})
	if err != nil || head <= 1000 {
		t.Fatalf("import head = %d err = %v, want > source head 1000", head, err)
	}
	changes, err := store.ListChangesSince(ctx, 0, 100)
	if err != nil || len(changes) != 3 {
		t.Fatalf("seeded changes = %d err = %v, want 3", len(changes), err)
	}
	for _, ch := range changes {
		if ch.Rev <= 1000 {
			t.Fatalf("seeded change rev = %d, must continue after source head 1000", ch.Rev)
		}
	}

	// 边缘从 0 重放仍收敛：水位抬高不改变记录内容与幂等语义。
	edge := openTestStore(t)
	if err = edge.ApplyRemoteChanges(ctx, changes); err != nil {
		t.Fatalf("replay from 0: %v", err)
	}
	for domain, records := range snap.Domains {
		got, err := edge.ListRecords(ctx, domain)
		if err != nil || len(got) != len(records) {
			t.Fatalf("replayed %s = %+v err = %v", domain, got, err)
		}
		for _, want := range records {
			found := false
			for _, rec := range got {
				if rec.Key == want.Key && rec.Hash == want.Hash && string(rec.Payload) == string(want.Payload) {
					found = true
				}
			}
			if !found {
				t.Fatalf("replayed %s missing %+v in %+v", domain, want, got)
			}
		}
	}
}

func TestImportSnapshotIsIdempotentAndGuardsNonEmptyTarget(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	snap := importTestSnapshot(t, "")
	opts := ImportSnapshotOptions{SelfControllerID: "new-home", SelfInstanceID: "inst-new", CommittedGeneration: 5}
	first, err := store.ImportSnapshot(ctx, snap, opts)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	second, err := store.ImportSnapshot(ctx, snap, opts)
	if err != nil || second != first {
		t.Fatalf("idempotent import head = %d err = %v want %d", second, err, first)
	}
	var count int
	if err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM changes`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("change count = %d err = %v want 2", count, err)
	}

	other := importTestSnapshot(t, "-other")
	if _, err = store.ImportSnapshot(ctx, other, opts); !errors.Is(err, ErrImportSnapshotNotEmpty) {
		t.Fatalf("non-empty import err = %v want %v", err, ErrImportSnapshotNotEmpty)
	}
	opts.Discard = true
	if _, err = store.ImportSnapshot(ctx, other, opts); err != nil {
		t.Fatalf("discard import: %v", err)
	}
	if err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM changes`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("after discard count = %d err = %v want 2", count, err)
	}
}

// 曾为主控的库里可能留着 prune 水位：全量快照重建后，旧水位之下再没有可拉取的
// 变更（快照把记录重新播种到新 rev 段），留着它会让 base_rev=0 的边缘 adopt 时
// 永远撞 ErrRetentionGap。播种时必须把水位清零，但发号仍要承接源端 head。
func TestImportSnapshotResetsPrunedWatermark(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	const oldPruned int64 = 5000
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO state(id, instance_id, primary_instance_id, base_rev, pruned_through_rev)
VALUES(1, 'old-primary', '', ?, ?)
ON CONFLICT(id) DO UPDATE SET
	instance_id = excluded.instance_id,
	base_rev = excluded.base_rev,
	pruned_through_rev = excluded.pruned_through_rev`, oldPruned, oldPruned); err != nil {
		t.Fatalf("seed former-primary state: %v", err)
	}
	if got, err := store.PrunedThroughRev(ctx); err != nil || got != oldPruned {
		t.Fatalf("precondition pruned = %d err = %v want %d", got, err, oldPruned)
	}

	snap := importTestSnapshot(t, "-reset")
	snap.HeadRev = 1000
	hash, err := SnapshotHash(snap)
	if err != nil {
		t.Fatal(err)
	}
	snap.SnapshotHash = hash

	head, err := store.ImportSnapshot(ctx, snap, ImportSnapshotOptions{
		SelfControllerID: "new-home", SelfInstanceID: "inst-new",
		CommittedGeneration: 5, Discard: true,
	})
	if err != nil {
		t.Fatalf("discard import: %v", err)
	}
	if got, err := store.PrunedThroughRev(ctx); err != nil || got != 0 {
		t.Errorf("pruned after import = %d err = %v want 0", got, err)
	}
	if head < snap.HeadRev {
		t.Errorf("import head = %d want >= snap.HeadRev %d", head, snap.HeadRev)
	}
	headNow, err := store.HeadRev(ctx)
	if err != nil {
		t.Fatalf("HeadRev: %v", err)
	}
	if headNow < snap.HeadRev {
		t.Errorf("HeadRev = %d want >= snap.HeadRev %d", headNow, snap.HeadRev)
	}

	feed, err := NewChangeFeed(store)
	if err != nil {
		t.Fatal(err)
	}
	changes, feedHead, err := feed.Page(ctx, 0, 100)
	if err != nil {
		t.Errorf("feed.Page(since=0) after import: %v", err)
	}
	if feedHead < snap.HeadRev {
		t.Errorf("feed head = %d want >= %d", feedHead, snap.HeadRev)
	}
	if len(changes) != len(importRecords(snap)) {
		t.Fatalf("seeded changes = %d want %d", len(changes), len(importRecords(snap)))
	}
	for _, ch := range changes {
		if ch.Rev <= snap.HeadRev {
			t.Errorf("seeded rev = %d want > source head %d", ch.Rev, snap.HeadRev)
		}
	}
	// 新主控的播种记录必须能从 0 一路重放到边缘库。
	edge := openTestStore(t)
	if err = edge.ApplyRemoteChanges(ctx, changes); err != nil {
		t.Fatalf("replay from 0: %v", err)
	}
	for domain, records := range snap.Domains {
		got, err := edge.ListRecords(ctx, domain)
		if err != nil || len(got) != len(records) {
			t.Fatalf("replayed %s = %+v err = %v", domain, got, err)
		}
	}
}

// 全量快照重建的控制面必须从干净的幂等/派生状态起步。非 Discard 路径的
// "空目标" 判定只看 records/changes/bindings/state，残留的 applied_changes
// 会让边缘随后推来的同 change_id 被误判成已应用而静默丢失。
func TestImportSnapshotClearsStaleAppliedChangesWithoutDiscard(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	const staleID = "edge-push-from-old-primary"
	if err := store.MarkChangeApplied(ctx, staleID, 5000); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO pending(domain, key, change_id, base_hash, payload, deleted, created_at)
		 VALUES('prefs', 'leftover', 'old-change', '', '', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO conflicts(id, domain, key, created_at)
		 VALUES('old-conflict', 'prefs', 'leftover', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed stale state: %v", err)
		}
	}
	if applied, err := store.ChangeApplied(ctx, staleID); err != nil || !applied {
		t.Fatalf("precondition applied = %v err = %v", applied, err)
	}

	snap := importTestSnapshot(t, "-stale-applied")
	if _, err := store.ImportSnapshot(ctx, snap, ImportSnapshotOptions{
		SelfControllerID: "new-home", SelfInstanceID: "inst-new", CommittedGeneration: 5,
	}); err != nil {
		t.Fatalf("non-discard import: %v", err)
	}
	for _, table := range []string{"applied_changes", "pending", "conflicts"} {
		if n := countRows(t, store, table); n != 0 {
			t.Errorf("%s rows after import = %d want 0", table, n)
		}
	}
	if applied, err := store.ChangeApplied(ctx, staleID); err != nil || applied {
		t.Errorf("stale change_id still applied = %v err = %v", applied, err)
	}

	domain := newMemDomain(DomainPreferences)
	registry, err := NewRegistry(domain)
	if err != nil {
		t.Fatal(err)
	}
	capturer, err := NewCapturer(store, registry, "new-home")
	if err != nil {
		t.Fatal(err)
	}
	pusher, err := NewPusher(store, registry, capturer)
	if err != nil {
		t.Fatal(err)
	}
	const payload = `{"from":"edge"}`
	batch, err := pusher.Push(ctx, PushRequest{InstanceID: "edge-1", Changes: []PushChange{
		pushChange(staleID, DomainPreferences, "edge-only", "", payload, false),
	}})
	if err != nil {
		t.Fatalf("push after import: %v", err)
	}
	if len(batch.Results) != 1 || batch.Results[0].Reason == "duplicate change_id" {
		t.Fatalf("push results = %+v, stale change_id must not be treated as duplicate", batch.Results)
	}
	rec, ok, err := store.GetRecord(ctx, DomainPreferences, "edge-only")
	if err != nil || !ok || string(rec.Payload) != payload {
		t.Fatalf("pushed record = %+v ok = %v err = %v", rec, ok, err)
	}
}

func TestImportSnapshotRejectsStaleGenerationUpsert(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	snap := importTestSnapshot(t, "")
	if _, err := store.ImportSnapshot(ctx, snap, ImportSnapshotOptions{
		SelfControllerID: "new-home", SelfInstanceID: "inst-new", CommittedGeneration: 5,
	}); err != nil {
		t.Fatalf("import: %v", err)
	}
	err := store.UpsertBinding(ctx, Binding{
		AccountID: "u_1", ControllerID: "old-home", ControllerInstanceID: "old-inst",
		Generation: 4, LeaseExpiresAt: time.Now().Add(time.Hour),
	})
	if err == nil {
		t.Fatal("stale generation upsert must be rejected")
	}
}
