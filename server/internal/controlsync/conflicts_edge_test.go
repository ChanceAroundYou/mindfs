package controlsync

import (
	"encoding/json"
	"strings"
	"testing"
)

// 早期建的库没有这两列；CREATE TABLE IF NOT EXISTS 不会补，必须靠迁移补上，
// 否则升级后第一次读冲突卡就报 "no such column"。
func TestMigrateAddsConflictDeleteColumnsToExistingDB(t *testing.T) {
	store, prefs, _, resolver := newResolverFixture(t)
	ctx := t.Context()
	for _, col := range []string{"local_deleted", "remote_deleted"} {
		if _, err := store.db.ExecContext(ctx, "ALTER TABLE conflicts DROP COLUMN "+col); err != nil {
			t.Fatalf("模拟旧库（删 %s）: %v", col, err)
		}
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate 补列: %v", err)
	}
	ancestor := recordHash(t, DomainPreferences, "agents", `{"v":"ancestor"}`)
	prefs.set("agents", `{"v":"ancestor"}`)
	id := seedConflict(t, store, Conflict{
		ID:            "pull:preferences:agents",
		Domain:        DomainPreferences,
		Key:           "agents",
		LocalDeleted:  true,
		LocalHash:     ancestor,
		RemotePayload: json.RawMessage(`{"v":"remote"}`),
	})
	views, err := resolver.List(ctx)
	if err != nil || len(views) != 1 {
		t.Fatalf("List = %d 条, %v", len(views), err)
	}
	if !views[0].LocalDeleted || views[0].RemoteDeleted {
		t.Fatalf("删除标记没读回来：%+v", views[0])
	}
	if err := resolver.Resolve(ctx, id, ConflictChoiceLocal, nil); err != nil {
		t.Fatalf("Resolve(local): %v", err)
	}
	if _, ok := prefs.items["agents"]; ok {
		t.Fatalf("选 local 删除后权威存储仍留着记录")
	}
}

// 选了合并值就是「内容变了」：change_id 必须换。主节点按 applied_changes 去重，
// 沿用旧 id 会让这份合并值被当成已经应用过的变更而静默丢掉。
func TestResolvePayloadFromEdgeMintsNewChangeID(t *testing.T) {
	store, prefs, _, resolver := newResolverFixture(t)
	resolver.WithPendingIDs("edge-pc")
	ctx := t.Context()
	prefs.set("agents", `{"v":"local"}`)
	if err := store.PutPending(ctx, PendingChange{
		ChangeID: "edge-pc:preferences:agents:41", Domain: DomainPreferences, Key: "agents",
		BaseHash: recordHash(t, DomainPreferences, "agents", `{"v":"ancestor"}`),
		Payload:  json.RawMessage(`{"v":"local"}`),
	}); err != nil {
		t.Fatalf("PutPending: %v", err)
	}
	id := seedConflict(t, store, Conflict{
		ID:            "pull:preferences:agents",
		Domain:        DomainPreferences,
		Key:           "agents",
		LocalPayload:  json.RawMessage(`{"v":"local"}`),
		RemotePayload: json.RawMessage(`{"v":"remote"}`),
	})
	if err := resolver.Resolve(ctx, id, ConflictChoicePayload, []byte(`{"v":"merged"}`)); err != nil {
		t.Fatalf("Resolve(payload): %v", err)
	}
	pending, ok, err := store.PendingChange(ctx, DomainPreferences, "agents")
	if err != nil || !ok {
		t.Fatalf("pending 应保留：ok=%v err=%v", ok, err)
	}
	if pending.ChangeID == "edge-pc:preferences:agents:41" || pending.ChangeID == "" {
		t.Fatalf("change_id = %q，合并值必须换新身份", pending.ChangeID)
	}
	if !strings.HasPrefix(pending.ChangeID, "edge-pc:preferences:agents:") {
		t.Fatalf("change_id = %q，应带本机身份前缀", pending.ChangeID)
	}
}

// 选 local 推的还是本地那一版，身份不该动 —— 换了号等于告诉主节点这是新变更，
// 幂等保护就失效了。
func TestResolveLocalFromEdgeKeepsChangeID(t *testing.T) {
	store, prefs, _, resolver := newResolverFixture(t)
	resolver.WithPendingIDs("edge-pc")
	ctx := t.Context()
	prefs.set("agents", `{"v":"local"}`)
	if err := store.PutPending(ctx, PendingChange{
		ChangeID: "edge-pc:preferences:agents:41", Domain: DomainPreferences, Key: "agents",
		BaseHash: recordHash(t, DomainPreferences, "agents", `{"v":"ancestor"}`),
		Payload:  json.RawMessage(`{"v":"local"}`),
	}); err != nil {
		t.Fatalf("PutPending: %v", err)
	}
	id := seedConflict(t, store, Conflict{
		ID:            "pull:preferences:agents",
		Domain:        DomainPreferences,
		Key:           "agents",
		LocalPayload:  json.RawMessage(`{"v":"local"}`),
		RemotePayload: json.RawMessage(`{"v":"remote"}`),
	})
	if err := resolver.Resolve(ctx, id, ConflictChoiceLocal, nil); err != nil {
		t.Fatalf("Resolve(local): %v", err)
	}
	pending, ok, err := store.PendingChange(ctx, DomainPreferences, "agents")
	if err != nil || !ok {
		t.Fatalf("pending 应保留：ok=%v err=%v", ok, err)
	}
	if pending.ChangeID != "edge-pc:preferences:agents:41" {
		t.Fatalf("change_id = %q，选 local 时不该换号", pending.ChangeID)
	}
}
