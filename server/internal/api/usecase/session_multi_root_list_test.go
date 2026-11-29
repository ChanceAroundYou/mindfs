package usecase

import (
	"context"
	"testing"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// 多项目侧栏默认全量展示：没有 limit_per_root 之类的按项目截断，
// 每个项目的全部顶层会话都要回来，子会话仍只按 parent_session_key 挂在父会话下。
func TestListMultiRootSessionsReturnsAllTopLevelSessions(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("root-all", "Root All", t.TempDir())
	manager := session.NewManager(root)
	registry := &multiRootSearchTestRegistry{
		roots:    []rootfs.RootInfo{root},
		managers: map[string]*session.Manager{root.ID: manager},
	}
	service := Service{Registry: registry}

	for i := 0; i < 8; i++ {
		if _, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "top-level"}); err != nil {
			t.Fatalf("create top-level session %d: %v", i, err)
		}
	}
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "parent"})
	if err != nil {
		t.Fatalf("create parent session: %v", err)
	}
	if _, err := manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: parent.Key,
		Name:             "child",
	}); err != nil {
		t.Fatalf("create child session: %v", err)
	}

	out, err := service.ListMultiRootSessions(ctx, ListMultiRootSessionsInput{})
	if err != nil {
		t.Fatalf("ListMultiRootSessions returned error: %v", err)
	}
	if len(out.Groups) != 1 {
		t.Fatalf("groups = %d, want 1: %#v", len(out.Groups), out.Groups)
	}
	group := out.Groups[0]
	if group.TotalCount != 9 {
		t.Fatalf("total count = %d, want 9 top-level sessions", group.TotalCount)
	}
	topLevel := 0
	nested := 0
	for _, item := range group.Sessions {
		if item.ParentSessionKey != "" {
			nested++
			continue
		}
		topLevel++
	}
	if topLevel != 9 {
		t.Fatalf("top-level sessions = %d, want all 9 (no per-root limit)", topLevel)
	}
	if nested != 1 {
		t.Fatalf("nested child sessions = %d, want 1", nested)
	}

	limited, err := service.ListMultiRootSessions(ctx, ListMultiRootSessionsInput{LimitPerRoot: 3})
	if err != nil {
		t.Fatalf("ListMultiRootSessions with limit returned error: %v", err)
	}
	limitedTopLevel := 0
	for _, item := range limited.Groups[0].Sessions {
		if item.ParentSessionKey == "" {
			limitedTopLevel++
		}
	}
	if limitedTopLevel != 3 {
		t.Fatalf("limited top-level sessions = %d, want 3", limitedTopLevel)
	}
}
