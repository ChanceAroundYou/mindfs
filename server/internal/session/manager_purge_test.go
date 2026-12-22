package session

import (
	"context"
	"testing"
	"time"

	rootfs "mindfs/server/internal/fs"
)

func TestPurgeByTypeBeforeRemovesOnlyExpiredDispatchSessions(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	current := t0
	manager := NewManager(root, WithClock(func() time.Time { return current }))
	ctx := context.Background()

	oldDispatch, err := manager.Create(ctx, CreateInput{Type: TypeDispatch, Name: "dispatch-old"})
	if err != nil {
		t.Fatalf("create old dispatch: %v", err)
	}
	oldChat, err := manager.Create(ctx, CreateInput{Type: TypeChat, Name: "普通会话"})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}
	current = t0.Add(30 * time.Minute)
	freshDispatch, err := manager.Create(ctx, CreateInput{Type: TypeDispatch, Name: "dispatch-fresh"})
	if err != nil {
		t.Fatalf("create fresh dispatch: %v", err)
	}

	cutoff := t0.Add(10 * time.Minute)
	purged, err := manager.PurgeByTypeBefore(ctx, TypeDispatch, cutoff, nil)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if len(purged) != 1 || purged[0] != oldDispatch.Key {
		t.Fatalf("purged = %v, want [%s]", purged, oldDispatch.Key)
	}
	if _, err := manager.Get(ctx, oldDispatch.Key, 0); err == nil {
		t.Fatal("expired dispatch session still readable")
	}
	if _, err := manager.Get(ctx, freshDispatch.Key, 0); err != nil {
		t.Fatalf("fresh dispatch session was purged: %v", err)
	}
	if _, err := manager.Get(ctx, oldChat.Key, 0); err != nil {
		t.Fatalf("visible session must never be purged: %v", err)
	}
}

func TestPurgeByTypeBeforeHonorsSkip(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	manager := NewManager(root, WithClock(func() time.Time { return t0 }))
	ctx := context.Background()

	busy, err := manager.Create(ctx, CreateInput{Type: TypeDispatch, Name: "dispatch-busy"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	idle, err := manager.Create(ctx, CreateInput{Type: TypeDispatch, Name: "dispatch-idle"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	purged, err := manager.PurgeByTypeBefore(ctx, TypeDispatch, t0.Add(time.Minute), func(key string) bool {
		return key == busy.Key
	})
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if len(purged) != 1 || purged[0] != idle.Key {
		t.Fatalf("purged = %v, want [%s]", purged, idle.Key)
	}
	if _, err := manager.Get(ctx, busy.Key, 0); err != nil {
		t.Fatalf("skipped session was purged: %v", err)
	}
}

func TestPurgeByTypeBeforeRejectsBadInput(t *testing.T) {
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)
	ctx := context.Background()
	if _, err := manager.PurgeByTypeBefore(ctx, "", time.Now(), nil); err == nil {
		t.Fatal("empty type should fail")
	}
	if _, err := manager.PurgeByTypeBefore(ctx, TypeDispatch, time.Time{}, nil); err == nil {
		t.Fatal("zero cutoff should fail")
	}
}
