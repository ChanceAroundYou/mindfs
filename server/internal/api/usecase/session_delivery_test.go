package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func newDeliveryService(t *testing.T) (*Service, *session.Manager, string, string) {
	t.Helper()
	dir := t.TempDir()
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", dir))
	service := &Service{Registry: &senderTestRegistry{rootID: "mindfs", manager: manager}}
	return service, manager, dir, "mindfs"
}

func countPersistedUserRows(t *testing.T, manager *session.Manager, key string) int {
	t.Helper()
	current, err := manager.Get(context.Background(), key, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return countUserRows(current)
}

func TestSendMessageDeliveryIDDeduplicatesWithoutContentCheck(t *testing.T) {
	ctx := context.Background()
	service, manager, _, rootID := newDeliveryService(t)
	defer manager.Shutdown()
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Delivery"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	base := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// 第一次投递执行并持久化。
	if err := service.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, Agent: "claude", DeliveryID: "delivery-1",
		Content: "first body", UserTimestamp: base,
	}); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if got := countPersistedUserRows(t, manager, created.Key); got != 1 {
		t.Fatalf("first user rows = %d, want 1", got)
	}

	// 同 ID 换正文也必须是重放：不落新行、不起新回合。
	if err := service.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, Agent: "claude", DeliveryID: "delivery-1",
		Content: "completely different body", UserTimestamp: base.Add(time.Minute),
	}); err != nil {
		t.Fatalf("replay same delivery: %v", err)
	}
	if got := countPersistedUserRows(t, manager, created.Key); got != 1 {
		t.Fatalf("replay user rows = %d, want 1 (delivery ID must not depend on content)", got)
	}

	// 换 ID 即使正文相同也是新投递（时间错开 5s 内容容忍窗，避免既有内容判重）。
	if err := service.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, Agent: "claude", DeliveryID: "delivery-2",
		Content: "first body", UserTimestamp: base.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("different delivery same content: %v", err)
	}
	if got := countPersistedUserRows(t, manager, created.Key); got != 2 {
		t.Fatalf("different delivery user rows = %d, want 2", got)
	}

	// 空 ID 保持普通会话行为：每次发送都执行，不做投递去重。
	for i, content := range []string{"plain first", "plain second"} {
		if err := service.SendMessage(ctx, SendMessageInput{
			RootID: rootID, Key: created.Key, Agent: "claude",
			Content: content, UserTimestamp: base.Add(time.Duration(3+i) * time.Minute),
		}); err != nil {
			t.Fatalf("empty delivery send %d: %v", i, err)
		}
	}
	if got := countPersistedUserRows(t, manager, created.Key); got != 4 {
		t.Fatalf("empty delivery user rows = %d, want 4", got)
	}
}

func TestSendMessageDeliveryReplayAndUnknownAcrossRestart(t *testing.T) {
	ctx := context.Background()
	service, manager, dir, rootID := newDeliveryService(t)
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Restart"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	base := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	if err := service.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, Agent: "claude", DeliveryID: "done-id",
		Content: "done body", UserTimestamp: base,
	}); err != nil {
		t.Fatalf("first send: %v", err)
	}
	// 直接写入一条 started 记录，模拟接收端认领后、收尾前进程中断。
	if disposition, err := manager.ClaimDelivery(ctx, created.Key, "crashed-id"); err != nil || disposition != session.DeliveryClaimed {
		t.Fatalf("seed crashed claim = (%q, %v)", disposition, err)
	}
	if err := manager.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	reopened := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", dir))
	defer reopened.Shutdown()
	restarted := &Service{Registry: &senderTestRegistry{rootID: rootID, manager: reopened}}

	if err := restarted.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, Agent: "claude", DeliveryID: "done-id",
		Content: "replay after restart", UserTimestamp: base.Add(time.Minute),
	}); err != nil {
		t.Fatalf("completed replay after restart: %v", err)
	}
	if got := countPersistedUserRows(t, reopened, created.Key); got != 1 {
		t.Fatalf("user rows after completed replay = %d, want 1", got)
	}

	called := false
	var completed MessageComplete
	err = restarted.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, Agent: "claude", DeliveryID: "crashed-id",
		Content: "retry after restart", UserTimestamp: base.Add(2 * time.Minute),
		OnComplete: func(got MessageComplete) {
			called = true
			completed = got
		},
	})
	if !errors.Is(err, ErrDeliveryOutcomeUnknown) {
		t.Fatalf("crashed replay error = %v, want ErrDeliveryOutcomeUnknown", err)
	}
	if err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("crashed replay error must explicitly ask for verification: %v", err)
	}
	var unknown *session.DeliveryOutcomeUnknownError
	if !errors.As(err, &unknown) || unknown.DeliveryID != "crashed-id" || unknown.SessionKey != created.Key {
		t.Fatalf("crashed replay detail = %#v", err)
	}
	if !called || completed.Err == nil {
		t.Fatalf("OnComplete on unknown replay = called=%v err=%v, want explicit error", called, completed.Err)
	}
	if got := countPersistedUserRows(t, reopened, created.Key); got != 1 {
		t.Fatalf("user rows after crashed replay = %d, want 1", got)
	}
}

func TestSendMessageFailedDeliveryMarksUnknownAndRejectsReplay(t *testing.T) {
	ctx := context.Background()
	service, manager, _, rootID := newDeliveryService(t)
	defer manager.Shutdown()
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeCommand, Name: "Failed"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	firstErr := service.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, DeliveryID: "failed-id",
		Content: "", UserTimestamp: time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC),
	})
	if firstErr == nil {
		t.Fatal("first failed delivery unexpectedly succeeded")
	}
	record, found, err := manager.GetDelivery(ctx, created.Key, "failed-id")
	if err != nil || !found || record.State != session.DeliveryStateUnknown {
		t.Fatalf("failed delivery receipt = (%#v, found=%v, err=%v), want unknown", record, found, err)
	}
	if !strings.Contains(record.LastError, "command required") {
		t.Fatalf("failed delivery last_error = %q, want command required", record.LastError)
	}

	replayErr := service.SendMessage(ctx, SendMessageInput{
		RootID: rootID, Key: created.Key, DeliveryID: "failed-id",
		Content: "command retry", UserTimestamp: time.Date(2026, 12, 19, 14, 1, 0, 0, time.UTC),
	})
	if !errors.Is(replayErr, ErrDeliveryOutcomeUnknown) {
		t.Fatalf("replay of failed delivery = %v, want explicit outcome unknown", replayErr)
	}
	if replayErr == nil || !strings.Contains(replayErr.Error(), "command required") {
		t.Fatalf("replay error = %v, want prior failure detail preserved", replayErr)
	}
}
