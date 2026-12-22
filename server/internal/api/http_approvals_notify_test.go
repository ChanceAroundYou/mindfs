package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/channels/feishu"
	"mindfs/server/internal/kanban"
)

// TestApprovalCreationBroadcastsWSAndReadOnlyAlert 钉住审批卡的对外可见面：
//   - WS 必须广播 pending_asks.changed（增量）；
//   - 发起会话的 aux_flags.approval_waiting 置真（决定后清）；
//   - 只读提醒：notifyscript 载荷 type=approval.waiting，Feishu 记一张 KindNotice 卡
//     （不是可点击的交互卡片）。
func TestApprovalCreationBroadcastsWSAndReadOnlyAlert(t *testing.T) {
	app, rootID, sessionKey := newTaskQuestionTestApp(t, "task-approval")

	out, notifySvc := captureNotifyScript(t)
	app.Notify = notifySvc
	cardStore := feishu.NewStore(filepath.Join(t.TempDir(), "cards.json"))
	if err := cardStore.Load(); err != nil {
		t.Fatalf("feishu store load: %v", err)
	}
	app.Feishu = feishu.New(feishu.Config{NodeID: "home"}, cardStore, nil)

	conn := dialHub(t, app.GetSessionStreamHub())
	ctx := context.Background()
	l := kanban.NewPendingAskApprovalLifecycle(app.Kanban, func() string { return "acct-1" })
	in := kanban.TaskApprovalRequest{OriginRootID: rootID, OriginSession: sessionKey, OriginNode: "home", TargetNode: "wsl", ActionKind: "session.delete", Summary: "删除会话 sess1"}
	a, err := l.CreateTaskApprovalWithID(ctx, in, "appr_1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.NotifyPendingApprovalCreated(ctx, a); err != nil {
		t.Fatal(err)
	}
	created := readBroadcast(t, conn, "pending_asks.changed")
	if len(created.Payload) != 0 {
		t.Fatal("unexpected private data in broadcast")
	}
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var waiting bool
	for time.Now().Before(deadline) {
		meta, err := manager.GetMeta(context.Background(), sessionKey)
		if err == nil && meta != nil && meta.Aux.ApprovalWaiting {
			waiting = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("aux_flags.approval_waiting not set on origin session")
	}

	// 只读提醒：notifyscript 收到 approval.waiting。
	payloads := waitNotificationLines(t, out, 1)
	if len(payloads) < 1 || payloads[0].Type != "approval.waiting" {
		t.Fatalf("notify payload = %#v, want type approval.waiting", payloads)
	}

	// Feishu 只登记 KindNotice（纯文本通知），没有交互卡片。
	cards := cardStore.List()
	if len(cards) != 1 {
		t.Fatalf("feishu cards = %d, want 1", len(cards))
	}
	if cards[0].Kind != feishu.KindNotice {
		t.Fatalf("feishu card kind = %q, want notice", cards[0].Kind)
	}

	other, err := l.CreateTaskApprovalWithID(ctx, in, "appr_2", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, other.ID} {
		settled, err := l.CancelTaskApprovalForUser(ctx, id, "acct-1", "cancel")
		if err != nil {
			t.Fatal(err)
		}
		app.PendingApprovalChanged(ctx, settled)
		readBroadcast(t, conn, "pending_asks.changed")
		if id == a.ID {
			meta, err := manager.GetMeta(ctx, sessionKey)
			if err != nil || meta == nil || !meta.Aux.ApprovalWaiting {
				t.Fatal("cleared flag with another pending ask")
			}
		}
	}
	var cleared bool
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		meta, err := manager.GetMeta(context.Background(), sessionKey)
		if err == nil && meta != nil && !meta.Aux.ApprovalWaiting {
			cleared = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !cleared {
		t.Fatal("aux_flags.approval_waiting not cleared after settle")
	}
}
