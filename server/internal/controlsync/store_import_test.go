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
