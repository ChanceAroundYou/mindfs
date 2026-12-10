package session

import (
	"context"
	"testing"
	"time"

	rootfs "mindfs/server/internal/fs"
)

// dispatch 一次性会话和 router 一样是隐藏控制面：不进列表/计数/元数据/搜索，
// 但按 key 的 Get 必须可读，回执要靠它核对子会话。
func TestDispatchSessionHiddenFromListSearchCountLatest(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	manager := NewManager(root, WithClock(func() time.Time { return now }))
	ctx := context.Background()

	visible, err := manager.Create(ctx, CreateInput{Type: TypeChat, Name: "普通会话"})
	if err != nil {
		t.Fatalf("create visible: %v", err)
	}
	manager.now = func() time.Time { return now.Add(time.Hour) }
	hidden, err := manager.Create(ctx, CreateInput{Type: TypeDispatch, Name: "dispatch-20261210T090000Z"})
	if err != nil {
		t.Fatalf("create dispatch: %v", err)
	}

	items, err := manager.List(ctx, ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 1 || items[0].Key != visible.Key {
		t.Fatalf("List = %#v, want only %q", items, visible.Key)
	}

	count, err := manager.Count(ctx, ListOptions{})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("Count = %d, want 1", count)
	}

	metas, err := manager.ListMetas(ctx)
	if err != nil {
		t.Fatalf("list metas: %v", err)
	}
	if len(metas) != 1 || metas[0].Key != visible.Key {
		t.Fatalf("ListMetas = %#v, want only %q", metas, visible.Key)
	}

	latest, err := manager.LatestSessionUpdatedAt(ctx)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if !latest.Equal(visible.UpdatedAt) {
		t.Fatalf("latest = %v, want visible %v (dispatch must not surface)", latest, visible.UpdatedAt)
	}

	hits, err := manager.Search(ctx, SearchOptions{Query: "dispatch", Limit: 20})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	for _, hit := range hits {
		if hit.Key == hidden.Key {
			t.Fatalf("dispatch session leaked into search: %#v", hit)
		}
	}

	if _, err := manager.SetArchived(ctx, hidden.Key, true); err != nil {
		t.Fatalf("archive dispatch: %v", err)
	}
	archived, err := manager.List(ctx, ListOptions{ArchivedMode: "only"})
	if err != nil {
		t.Fatalf("list archived: %v", err)
	}
	if len(archived) != 0 {
		t.Fatalf("archived dispatch leaked: %#v", archived)
	}

	loaded, err := manager.Get(ctx, hidden.Key, 0)
	if err != nil {
		t.Fatalf("get dispatch: %v", err)
	}
	if loaded == nil || loaded.Type != TypeDispatch {
		t.Fatalf("Get dispatch = %#v", loaded)
	}
}
