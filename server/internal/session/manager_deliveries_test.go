package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	rootfs "mindfs/server/internal/fs"
)

func newDeliveryTestManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	dir := t.TempDir()
	manager := NewManager(rootfs.NewRootInfo("mindfs", "mindfs", dir))
	created, err := manager.Create(context.Background(), CreateInput{Type: TypeChat, Name: "Delivery"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return manager, dir, created.Key
}

func TestClaimDeliveryDeduplicatesBySessionAndDeliveryID(t *testing.T) {
	ctx := context.Background()
	manager, _, key := newDeliveryTestManager(t)
	defer manager.Shutdown()

	disposition, err := manager.ClaimDelivery(ctx, key, "delivery-1")
	if err != nil || disposition != DeliveryClaimed {
		t.Fatalf("first claim = (%q, %v), want claimed", disposition, err)
	}
	record, found, err := manager.GetDelivery(ctx, key, "delivery-1")
	if err != nil || !found || record.State != DeliveryStateStarted {
		t.Fatalf("stored claim = (%#v, found=%v, err=%v), want started", record, found, err)
	}

	disposition, err = manager.ClaimDelivery(ctx, key, "delivery-1")
	if disposition != DeliveryOutcomeUnknown || !errors.Is(err, ErrDeliveryOutcomeUnknown) {
		t.Fatalf("duplicate in-flight claim = (%q, %v), want explicit unknown", disposition, err)
	}
	var unknown *DeliveryOutcomeUnknownError
	if !errors.As(err, &unknown) || unknown.SessionKey != key || unknown.DeliveryID != "delivery-1" || unknown.State != DeliveryStateStarted {
		t.Fatalf("unknown error = %#v, want identity and started state", err)
	}
	if !strings.Contains(err.Error(), "verify") {
		t.Fatalf("unknown error must tell caller to verify: %q", err.Error())
	}

	if err := manager.CompleteDelivery(ctx, key, "delivery-1"); err != nil {
		t.Fatalf("CompleteDelivery: %v", err)
	}
	disposition, err = manager.ClaimDelivery(ctx, key, "delivery-1")
	if err != nil || disposition != DeliveryAlreadyCompleted {
		t.Fatalf("completed replay = (%q, %v), want already_completed", disposition, err)
	}

	// 同 ID 换会话是另一条投递；同会话换 ID 也是另一条投递。
	if disposition, err := manager.ClaimDelivery(ctx, "other-session", "delivery-1"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("same ID on another session = (%q, %v), want claimed", disposition, err)
	}
	if disposition, err := manager.ClaimDelivery(ctx, key, "delivery-2"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("different ID on same session = (%q, %v), want claimed", disposition, err)
	}

	if err := manager.MarkDeliveryOutcomeUnknown(ctx, key, "delivery-2", "turn failed: boom"); err != nil {
		t.Fatalf("MarkDeliveryOutcomeUnknown: %v", err)
	}
	disposition, err = manager.ClaimDelivery(ctx, key, "delivery-2")
	if disposition != DeliveryOutcomeUnknown || !errors.Is(err, ErrDeliveryOutcomeUnknown) {
		t.Fatalf("failed replay = (%q, %v), want explicit unknown", disposition, err)
	}
	if !errors.As(err, &unknown) || unknown.State != DeliveryStateUnknown || !strings.Contains(unknown.LastError, "boom") {
		t.Fatalf("failed replay detail = %#v", err)
	}

	if _, err := manager.ClaimDelivery(ctx, key, "   "); err == nil {
		t.Fatal("empty delivery id must be rejected by the session layer")
	}
	if _, err := manager.ClaimDelivery(ctx, " ", "delivery-3"); err == nil {
		t.Fatal("empty session key must be rejected")
	}
}

func TestDeliveryDedupSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	manager, dir, key := newDeliveryTestManager(t)
	created, err := manager.Create(ctx, CreateInput{Type: TypeChat, Name: "DeliverySecond"})
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if disposition, err := manager.ClaimDelivery(ctx, key, "done-before-restart"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("claim done = (%q, %v)", disposition, err)
	}
	if err := manager.CompleteDelivery(ctx, key, "done-before-restart"); err != nil {
		t.Fatalf("complete done: %v", err)
	}
	if disposition, err := manager.ClaimDelivery(ctx, key, "crashed-after-claim"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("claim crashed = (%q, %v)", disposition, err)
	}
	if disposition, err := manager.ClaimDelivery(ctx, key, "failed-before-restart"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("claim failed = (%q, %v)", disposition, err)
	}
	if err := manager.MarkDeliveryOutcomeUnknown(ctx, key, "failed-before-restart", "interrupted"); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if err := manager.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	reopened := NewManager(rootfs.NewRootInfo("mindfs", "mindfs", dir))
	defer reopened.Shutdown()

	disposition, err := reopened.ClaimDelivery(ctx, key, "done-before-restart")
	if err != nil || disposition != DeliveryAlreadyCompleted {
		t.Fatalf("completed after restart = (%q, %v), want already_completed", disposition, err)
	}
	// 崩溃留下的 started 与失败留下的 unknown 都必须显式报告需核实，而不是重放执行。
	for _, id := range []string{"crashed-after-claim", "failed-before-restart"} {
		disposition, err = reopened.ClaimDelivery(ctx, key, id)
		if disposition != DeliveryOutcomeUnknown || !errors.Is(err, ErrDeliveryOutcomeUnknown) {
			t.Fatalf("%s after restart = (%q, %v), want explicit unknown", id, disposition, err)
		}
		var unknown *DeliveryOutcomeUnknownError
		if !errors.As(err, &unknown) || unknown.DeliveryID != id || unknown.SessionKey != key {
			t.Fatalf("%s error detail = %#v", id, err)
		}
	}
	if disposition, err := reopened.ClaimDelivery(ctx, created.Key, "done-before-restart"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("same ID on independent session after restart = (%q, %v), want claimed", disposition, err)
	}
}

func TestDeleteSessionRemovesDeliveryReceipts(t *testing.T) {
	ctx := context.Background()
	manager, _, key := newDeliveryTestManager(t)
	defer manager.Shutdown()
	if disposition, err := manager.ClaimDelivery(ctx, key, "delivery-delete"); err != nil || disposition != DeliveryClaimed {
		t.Fatalf("claim = (%q, %v)", disposition, err)
	}
	if err := manager.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, found, err := manager.GetDelivery(ctx, key, "delivery-delete"); err != nil || found {
		t.Fatalf("delivery receipt after session delete = (found=%v, err=%v), want absent", found, err)
	}
}
