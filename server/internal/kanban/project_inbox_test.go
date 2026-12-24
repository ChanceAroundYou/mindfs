package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"

	"mindfs/server/internal/fs"
)

// Project Router 3a 可靠消息与跨节点投递（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 接收端先落库再回执；回执丢失时发送端保留本地待投递记录，原请求以同一个
// 稳定请求号重传。接收端按 request_id 去重返回原收据，不重新入队、不重建
// 收件行，消费只发生一次。回执与收件索引独立于 message_queue 的删除式消费，
// 能区分「已送入某 turn」与「该 turn 已实际处理」，普通会话不伪造 task_id。

var errLCMessageReceiptLost = errors.New("lc: receiver persisted but receipt was lost")

// lcMessageLink 模拟可断网、可丢回执的跨节点消息通道：把请求交给目标设备库的
// ProjectInboxStore.Receive，并可按需在接收端已落库后丢掉回执。
type lcMessageLink struct {
	mu              sync.Mutex
	online          bool
	target          *TaskStore
	dropReceiptOnce bool
	lookupEnabled   bool
	deliverCalls    int
	lookupCalls     int
}

func (l *lcMessageLink) ProjectMessageLinkAvailable() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.online
}

func (l *lcMessageLink) DeliverProjectMessage(ctx context.Context, req ProjectInboxRequest) (ProjectInboxReceipt, error) {
	l.mu.Lock()
	l.deliverCalls++
	online := l.online
	drop := l.dropReceiptOnce
	if drop {
		l.dropReceiptOnce = false
	}
	l.mu.Unlock()
	if !online {
		return ProjectInboxReceipt{}, ErrProjectDeliveryUnavailable
	}
	receipt, _, err := l.target.ProjectInbox().Receive(ctx, req)
	if err != nil {
		return ProjectInboxReceipt{}, err
	}
	if drop {
		return ProjectInboxReceipt{}, errLCMessageReceiptLost
	}
	return receipt, nil
}

func (l *lcMessageLink) LookupProjectMessageReceipt(ctx context.Context, requestID string) (ProjectInboxReceipt, bool, error) {
	l.mu.Lock()
	l.lookupCalls++
	online := l.online
	enabled := l.lookupEnabled
	l.mu.Unlock()
	if !online {
		return ProjectInboxReceipt{}, false, ErrProjectDeliveryUnavailable
	}
	if !enabled {
		return ProjectInboxReceipt{}, false, nil
	}
	receipt, err := l.target.ProjectInbox().GetReceipt(ctx, requestID)
	if errors.Is(err, ErrProjectInboxNotFound) {
		return ProjectInboxReceipt{}, false, nil
	}
	if err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	return receipt, true, nil
}

func (l *lcMessageLink) deliverCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deliverCalls
}

func lcOpenMessagePair(t *testing.T) (*TaskStore, *TaskStore) {
	t.Helper()
	tmp := t.TempDir()
	sender := lcOpenOwnershipStore(t, tmp+"/db-sender",
		fs.NewRootInfo("sender", "sender", tmp+"/sender"))
	receiver := lcOpenOwnershipStore(t, tmp+"/db-receiver",
		fs.NewRootInfo("receiver", "receiver", tmp+"/receiver"))
	return sender, receiver
}

func lcInboxRowCount(t *testing.T, store *TaskStore) int {
	t.Helper()
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM project_inbox_messages`).Scan(&count); err != nil {
		t.Fatalf("count inbox rows: %v", err)
	}
	return count
}

func TestLCMessageReplay(t *testing.T) {
	t.Run("receipt lost on retry consumes once", lcMessageReplayReceiptLost)
	t.Run("stable request id rejects changed payload and keeps same-text new request", lcMessageReplayIdempotency)
	t.Run("consume and process are distinct evidence with turn link", lcMessageReplayConsumeProcessEvidence)
	t.Run("task queue tx reuse and ordinary session never fabricates task id", lcMessageReplayQueueAndOrdinarySession)
	t.Run("target rebind isolates old delivery", lcMessageReplayTargetRebind)
	t.Run("offline resend checks receipt before retransmit", lcMessageReplayOfflineAndReceiptLookup)
	t.Run("reply persisted before waiter registration", lcMessageReplayReplyBeforeWait)
	t.Run("unknown backlog reconciles per original record", lcMessageReplayUnknownBacklog)
	t.Run("terminal revocation does not reopen work", lcMessageReplayTerminalRevocation)
	t.Run("sender stable request id rejects changed payload and keeps same-text new request", lcMessageReplaySenderIdempotency)
}

func lcMessageReplayReceiptLost(t *testing.T) {
	ctx := context.Background()
	sender, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	link := &lcMessageLink{online: true, target: receiver, dropReceiptOnce: true}
	delivery := NewProjectDeliveryStore(sender.db, link)

	req := ProjectInboxRequest{
		RequestID:      "req-lost-1",
		Scope:          ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-a"},
		Body:           "hello reliable message",
		BindingVersion: 0,
	}
	record, created, err := delivery.Submit(ctx, req)
	if err != nil || !created || record.State != ProjectDeliveryPending {
		t.Fatalf("Submit = %+v created=%v err=%v, want pending", record, created, err)
	}

	// 首次发送：接收端落库成功，但回执在返回途中丢失。
	if _, err := delivery.Deliver(ctx, req.RequestID); !errors.Is(err, errLCMessageReceiptLost) {
		t.Fatalf("Deliver first = %v, want lost receipt", err)
	}
	record, err = delivery.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryPending || record.Attempts != 1 {
		t.Fatalf("pending record after lost receipt = %+v err=%v", record, err)
	}
	if got := link.deliverCount(); got != 1 {
		t.Fatalf("deliver calls = %d, want 1", got)
	}
	if got := lcInboxRowCount(t, receiver); got != 1 {
		t.Fatalf("receiver inbox rows = %d, want 1 persisted", got)
	}

	// 发送端拿不到回执，以同一个请求号重传原请求；接收端按请求号去重返回原收据。
	receipt, err := delivery.Deliver(ctx, req.RequestID)
	if err != nil {
		t.Fatalf("Deliver retry: %v", err)
	}
	if receipt.State != ProjectInboxReceived || receipt.RequestID != req.RequestID {
		t.Fatalf("retry receipt = %+v, want received", receipt)
	}
	if got := link.deliverCount(); got != 2 {
		t.Fatalf("deliver calls after retry = %d, want 2 (same request retransmitted)", got)
	}
	if got := lcInboxRowCount(t, receiver); got != 1 {
		t.Fatalf("receiver inbox rows after retry = %d, want still 1", got)
	}
	record, err = delivery.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryDelivered || record.Receipt.State != ProjectInboxReceived {
		t.Fatalf("record after retry = %+v err=%v, want delivered/received", record, err)
	}

	// 收据记录送入哪个 turn；重复投递/重复确认都不产生第二次消费。
	target := ProjectInboxTarget{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-a", BindingVersion: 0}
	consumed, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-1", Target: target,
	})
	if err != nil || !transitioned {
		t.Fatalf("Consume = %+v transitioned=%v err=%v, want first consume", consumed, transitioned, err)
	}
	if consumed.State != ProjectInboxConsumed || consumed.TurnID != "turn-1" || consumed.ConsumedAt.IsZero() {
		t.Fatalf("consumed receipt = %+v", consumed)
	}

	dupReceipt, createdAgain, err := inbox.Receive(ctx, req)
	if err != nil || createdAgain || dupReceipt.State != ProjectInboxConsumed || dupReceipt.TurnID != "turn-1" {
		t.Fatalf("duplicate delivery after consume = %+v created=%v err=%v", dupReceipt, createdAgain, err)
	}
	again, transitionedAgain, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-2", Target: target,
	})
	if err != nil || transitionedAgain || again.TurnID != "turn-1" {
		t.Fatalf("second Consume = %+v transitioned=%v err=%v, want idempotent", again, transitionedAgain, err)
	}
	if got := lcInboxRowCount(t, receiver); got != 1 {
		t.Fatalf("receiver inbox rows after duplicate = %d, want 1", got)
	}

	// 发送端已拿到收据后重发不再调用链路。
	calls := link.deliverCount()
	if _, err := delivery.Deliver(ctx, req.RequestID); err != nil {
		t.Fatalf("Deliver after ack: %v", err)
	}
	if link.deliverCount() != calls {
		t.Fatalf("delivered request resent: calls %d -> %d", calls, link.deliverCount())
	}
}

func lcMessageReplayIdempotency(t *testing.T) {
	ctx := context.Background()
	_, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	req := ProjectInboxRequest{
		RequestID: "req-stable-1",
		Scope: ProjectInboxScope{
			RootID: "root-a", ProjectID: "proj-a", TaskID: "task-stable",
		},
		Body: "same body", PayloadJSON: `{"choice":"alpha"}`, BindingVersion: 2,
	}
	first, created, err := inbox.Receive(ctx, req)
	if err != nil || !created || first.State != ProjectInboxReceived || first.PayloadHash == "" {
		t.Fatalf("first Receive = %+v created=%v err=%v", first, created, err)
	}
	retry, created, err := inbox.Receive(ctx, req)
	if err != nil || created || retry.RequestID != req.RequestID ||
		retry.PayloadHash != first.PayloadHash || !retry.ReceivedAt.Equal(first.ReceivedAt) {
		t.Fatalf("same request retransmit = %+v created=%v err=%v", retry, created, err)
	}
	changedBody := req
	changedBody.Body = "different body"
	if _, _, err := inbox.Receive(ctx, changedBody); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("same id changed body err = %v, want conflict", err)
	}
	changedBinding := req
	changedBinding.BindingVersion = 3
	if _, _, err := inbox.Receive(ctx, changedBinding); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("same id changed target binding err = %v, want conflict", err)
	}
	if got := lcInboxRowCount(t, receiver); got != 1 {
		t.Fatalf("inbox rows after conflicts = %d, want 1", got)
	}

	sameTextNewID := req
	sameTextNewID.RequestID = "req-stable-2"
	second, created, err := inbox.Receive(ctx, sameTextNewID)
	if err != nil || !created || second.RequestID != "req-stable-2" ||
		second.PayloadHash != first.PayloadHash {
		t.Fatalf("same text new request = %+v created=%v err=%v", second, created, err)
	}
	if got := lcInboxRowCount(t, receiver); got != 2 {
		t.Fatalf("same text new request should be preserved: rows=%d", got)
	}
	target := ProjectInboxTarget{
		RootID: "root-a", ProjectID: "proj-a", TaskID: "task-stable", BindingVersion: 2,
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-a", Target: target,
	}); err != nil || !transitioned {
		t.Fatalf("consume first: transitioned=%v err=%v", transitioned, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: sameTextNewID.RequestID, TurnID: "turn-b", Target: target,
	}); err != nil || !transitioned {
		t.Fatalf("consume same-text new request: transitioned=%v err=%v", transitioned, err)
	}
	got, err := inbox.GetReceipt(ctx, req.RequestID)
	if err != nil || got.State != ProjectInboxConsumed || got.TurnID != "turn-a" {
		t.Fatalf("first receipt after new request consumed = %+v err=%v", got, err)
	}
}

func lcMessageReplayConsumeProcessEvidence(t *testing.T) {
	ctx := context.Background()
	_, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	req := ProjectInboxRequest{
		RequestID: "req-evidence-1",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a"},
		Body:      "project scoped message", BindingVersion: 4,
	}
	if _, created, err := inbox.Receive(ctx, req); err != nil || !created {
		t.Fatalf("Receive = created=%v err=%v", created, err)
	}
	target := ProjectInboxTarget{
		RootID: "root-a", ProjectID: "proj-a", BindingVersion: 4,
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: req.RequestID, Evidence: "too early",
	}); !errors.Is(err, ErrProjectInboxNotConsumed) {
		t.Fatalf("process before consume err = %v, want not consumed", err)
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: req.RequestID, Evidence: " ",
	}); !errors.Is(err, ErrProjectInboxInvalid) {
		t.Fatalf("empty process evidence err = %v, want invalid", err)
	}
	if _, _, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: "req-missing", TurnID: "turn-x", Target: target,
	}); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("consume missing err = %v, want not found", err)
	}
	if _, _, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, Target: target,
	}); !errors.Is(err, ErrProjectInboxInvalid) {
		t.Fatalf("consume without turn err = %v, want invalid", err)
	}

	consumed, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-42", Target: target,
	})
	if err != nil || !transitioned || consumed.State != ProjectInboxConsumed ||
		consumed.TurnID != "turn-42" || consumed.ConsumedAt.IsZero() ||
		!consumed.ProcessedAt.IsZero() || consumed.ProcessEvidence != "" {
		t.Fatalf("Consume = %+v transitioned=%v err=%v", consumed, transitioned, err)
	}
	again, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-43", Target: target,
	})
	if err != nil || transitioned || again.TurnID != "turn-42" || again.State != ProjectInboxConsumed {
		t.Fatalf("second Consume = %+v transitioned=%v err=%v", again, transitioned, err)
	}

	processed, transitioned, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: req.RequestID, Evidence: "turn-42:reply-recorded",
	})
	if err != nil || !transitioned || processed.State != ProjectInboxProcessed ||
		processed.TurnID != "turn-42" || processed.ProcessedAt.IsZero() ||
		processed.ProcessEvidence != "turn-42:reply-recorded" ||
		!processed.ConsumedAt.Equal(consumed.ConsumedAt) {
		t.Fatalf("ConfirmProcessed = %+v transitioned=%v err=%v", processed, transitioned, err)
	}
	kept, transitioned, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: req.RequestID, Evidence: "late-different-evidence",
	})
	if err != nil || transitioned || kept.ProcessEvidence != "turn-42:reply-recorded" ||
		!kept.ProcessedAt.Equal(processed.ProcessedAt) {
		t.Fatalf("repeat ConfirmProcessed = %+v transitioned=%v err=%v", kept, transitioned, err)
	}
	processedList, err := inbox.ListReceipts(ctx,
		ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a"}, ProjectInboxProcessed)
	if err != nil || len(processedList) != 1 || processedList[0].RequestID != req.RequestID ||
		processedList[0].TurnID != "turn-42" {
		t.Fatalf("ListReceipts processed = %+v err=%v", processedList, err)
	}
	if receivedList, err := inbox.ListReceipts(ctx,
		ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a"}, ProjectInboxReceived); err != nil || len(receivedList) != 0 {
		t.Fatalf("ListReceipts received = %+v err=%v", receivedList, err)
	}
}
