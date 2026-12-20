package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/channels/feishu"
)

// TestApprovalCreationBroadcastsWSAndReadOnlyAlert 钉住审批卡的对外可见面：
//   - WS 必须广播 approval.created / approval.updated（增量）；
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
	a := agentgw.Approval{
		ID: "appr_1", OriginRootID: rootID, OriginSession: sessionKey,
		OriginNode: "home", TargetNode: "wsl", ActionKind: "session.delete",
		Summary: "删除会话 sess1", Status: agentgw.ApprovalPending,
	}

	app.notifyApprovalCreated(context.Background(), a)
	created := readBroadcast(t, conn, "approval.created")
	if created.Payload["approval"] == nil {
		t.Fatalf("approval.created payload missing approval: %#v", created.Payload)
	}

	// aux_flags 置真（异步写库 + 广播；轮询等它落盘）。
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

	// 决定后清徽标并广播 approval.updated。
	settled := a
	settled.Status = agentgw.ApprovalExecuted
	app.notifyApprovalSettled(context.Background(), settled)
	readBroadcast(t, conn, "approval.updated")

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
