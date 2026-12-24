package kanban

import (
	"context"
	"errors"
	"testing"
)

func (l *lcMessageLink) setOnline(online bool) {
	l.mu.Lock()
	l.online = online
	l.mu.Unlock()
}

func (l *lcMessageLink) setLookup(enabled bool) {
	l.mu.Lock()
	l.lookupEnabled = enabled
	l.mu.Unlock()
}

func (l *lcMessageLink) dropNextReceipt() {
	l.mu.Lock()
	l.dropReceiptOnce = true
	l.mu.Unlock()
}

func (l *lcMessageLink) lookupCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lookupCalls
}

func lcMessageReplayOfflineAndReceiptLookup(t *testing.T) {
	ctx := context.Background()
	sender, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	link := &lcMessageLink{online: false, target: receiver}
	delivery := sender.ProjectDelivery(link)
	req := ProjectInboxRequest{
		RequestID: "req-offline-1",
		Scope: ProjectInboxScope{
			RootID: "root-a", ProjectID: "proj-a", SessionKey: "sess-a",
		},
		Body: "offline message", BindingVersion: 1,
	}
	record, created, err := delivery.Submit(ctx, req)
	if err != nil || !created || record.State != ProjectDeliveryPending {
		t.Fatalf("Submit offline = %+v created=%v err=%v", record, created, err)
	}
	if _, err := delivery.Deliver(ctx, req.RequestID); !errors.Is(err, ErrProjectDeliveryUnavailable) {
		t.Fatalf("Deliver offline err = %v, want unavailable", err)
	}
	record, err = delivery.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryPending || record.Attempts != 0 {
		t.Fatalf("offline record = %+v err=%v, want pending attempts=0", record, err)
	}
	if link.deliverCount() != 0 || link.lookupCount() != 0 {
		t.Fatalf("offline must not call link: deliver=%d lookup=%d",
			link.deliverCount(), link.lookupCount())
	}
	// pending 记录跨 Store 实例持久保留。
	reopened := NewProjectDeliveryStore(sender.db, link)
	record, err = reopened.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryPending || record.Request.RequestID != req.RequestID {
		t.Fatalf("reopened pending record = %+v err=%v", record, err)
	}
	result, err := reopened.FlushPending(ctx, "root-a")
	if !errors.Is(err, ErrProjectDeliveryUnavailable) || result.Pending != 1 || link.deliverCount() != 0 {
		t.Fatalf("FlushPending offline = %+v err=%v calls=%d", result, err, link.deliverCount())
	}

	// 上线后首投：接收端已落库，回执丢失；发送端保持 pending 并记一次尝试。
	link.setOnline(true)
	link.setLookup(false)
	link.dropNextReceipt()
	if _, err := reopened.Deliver(ctx, req.RequestID); !errors.Is(err, errLCMessageReceiptLost) {
		t.Fatalf("Deliver lost receipt err = %v", err)
	}
	if link.deliverCount() != 1 || lcInboxRowCount(t, receiver) != 1 {
		t.Fatalf("after lost receipt calls=%d rows=%d", link.deliverCount(), lcInboxRowCount(t, receiver))
	}
	record, err = reopened.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryPending || record.Attempts != 1 {
		t.Fatalf("record after lost receipt = %+v err=%v", record, err)
	}

	// 再次断网：仍不触达链路，已记录的尝试次数不变。
	link.setOnline(false)
	if _, err := reopened.Deliver(ctx, req.RequestID); !errors.Is(err, ErrProjectDeliveryUnavailable) {
		t.Fatalf("Deliver while offline again err = %v", err)
	}
	record, err = reopened.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryPending || record.Attempts != 1 {
		t.Fatalf("record while offline again = %+v err=%v", record, err)
	}

	// 重连补发前先查收据：接收端已有落库记录时直接采用，不再重传。
	link.setOnline(true)
	link.setLookup(true)
	receipt, err := reopened.Deliver(ctx, req.RequestID)
	if err != nil {
		t.Fatalf("Deliver reconnect lookup: %v", err)
	}
	if receipt.State != ProjectInboxReceived || receipt.RequestID != req.RequestID {
		t.Fatalf("looked-up receipt = %+v, want received", receipt)
	}
	if link.deliverCount() != 1 {
		t.Fatalf("receipt lookup should avoid retransmit: calls=%d, want 1", link.deliverCount())
	}
	record, err = reopened.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryDelivered || record.Attempts != 1 ||
		record.Receipt.State != ProjectInboxReceived {
		t.Fatalf("delivered by receipt lookup = %+v err=%v", record, err)
	}

	// 接收端消费后，等待方刷新收据能看到 consumed 与关联 turn。
	consumed, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-offline-1",
		Target: ProjectInboxTarget{
			RootID: "root-a", ProjectID: "proj-a", SessionKey: "sess-a", BindingVersion: 1,
		},
	})
	if err != nil || !transitioned || consumed.TurnID != "turn-offline-1" {
		t.Fatalf("receiver Consume = %+v transitioned=%v err=%v", consumed, transitioned, err)
	}
	refreshed, found, err := reopened.RefreshReceipt(ctx, req.RequestID)
	if err != nil || !found || refreshed.State != ProjectInboxConsumed ||
		refreshed.TurnID != "turn-offline-1" || refreshed.ConsumedAt.IsZero() {
		t.Fatalf("RefreshReceipt = %+v found=%v err=%v", refreshed, found, err)
	}
	if link.deliverCount() != 1 {
		t.Fatalf("refresh must not resend: deliver calls=%d, want 1", link.deliverCount())
	}
}

func lcMessageReplayReplyBeforeWait(t *testing.T) {
	ctx := context.Background()
	sender, receiver := lcOpenMessagePair(t)
	link := &lcMessageLink{online: true, target: receiver, lookupEnabled: true}
	delivery := sender.ProjectDelivery(link)
	inbox := receiver.ProjectInbox()
	req := ProjectInboxRequest{
		RequestID: "req-reply-1",
		Scope: ProjectInboxScope{
			RootID: "root-a", ProjectID: "proj-a", TaskID: "task-reply",
		},
		Body: "please reply", BindingVersion: 0,
	}
	if _, _, err := delivery.Submit(ctx, req); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	receipt, err := delivery.Deliver(ctx, req.RequestID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("Deliver = %+v err=%v", receipt, err)
	}
	if link.deliverCount() != 1 {
		t.Fatalf("deliver calls = %d, want 1", link.deliverCount())
	}
	target := ProjectInboxTarget{
		RootID: "root-a", ProjectID: "proj-a", TaskID: "task-reply", BindingVersion: 0,
	}

	// 接收端先完成送入 turn 与实际处理，等待方此时还没有登记。
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-reply-7", Target: target,
	}); err != nil || !transitioned {
		t.Fatalf("Consume before waiter: transitioned=%v err=%v", transitioned, err)
	}
	processed, transitioned, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: req.RequestID, Evidence: "reply:sent-message-9",
	})
	if err != nil || !transitioned || processed.State != ProjectInboxProcessed ||
		processed.TurnID != "turn-reply-7" {
		t.Fatalf("ConfirmProcessed before waiter = %+v transitioned=%v err=%v",
			processed, transitioned, err)
	}

	// 等待方后登记：按 scope 查 processed 收据并回读 turn 与处理证据。
	list, err := inbox.ListReceipts(ctx,
		ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-reply"},
		ProjectInboxProcessed)
	if err != nil || len(list) != 1 || list[0].RequestID != req.RequestID ||
		list[0].TurnID != "turn-reply-7" || list[0].ProcessEvidence != "reply:sent-message-9" {
		t.Fatalf("late waiter ListReceipts = %+v err=%v", list, err)
	}
	refreshed, found, err := delivery.RefreshReceipt(ctx, req.RequestID)
	if err != nil || !found || refreshed.State != ProjectInboxProcessed ||
		refreshed.TurnID != "turn-reply-7" || refreshed.ProcessEvidence != "reply:sent-message-9" {
		t.Fatalf("late waiter RefreshReceipt = %+v found=%v err=%v", refreshed, found, err)
	}

	// 重传原请求不会回退状态、重建新行或再消费；已存收据的重发不再触达链路。
	retry, created, err := inbox.Receive(ctx, req)
	if err != nil || created || retry.State != ProjectInboxProcessed ||
		retry.TurnID != "turn-reply-7" || retry.ProcessEvidence != "reply:sent-message-9" {
		t.Fatalf("retransmit after processed = %+v created=%v err=%v", retry, created, err)
	}
	calls := link.deliverCount()
	got, err := delivery.Deliver(ctx, req.RequestID)
	if err != nil || got.State != ProjectInboxProcessed || link.deliverCount() != calls {
		t.Fatalf("delivered resend = %+v err=%v calls %d->%d", got, err, calls, link.deliverCount())
	}
	record, err := delivery.GetRecord(ctx, req.RequestID)
	if err != nil || record.State != ProjectDeliveryDelivered || record.Receipt.State != ProjectInboxProcessed {
		t.Fatalf("record after refresh = %+v err=%v", record, err)
	}
	again, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-reply-8", Target: target,
	})
	if err != nil || transitioned || again.TurnID != "turn-reply-7" || again.State != ProjectInboxProcessed {
		t.Fatalf("Consume after processed = %+v transitioned=%v err=%v", again, transitioned, err)
	}
}

func lcMessageReplayUnknownBacklog(t *testing.T) {
	ctx := context.Background()
	sender, receiver := lcOpenMessagePair(t)
	link := &lcMessageLink{online: true, target: receiver}
	delivery := sender.ProjectDelivery(link)
	reqA := ProjectInboxRequest{
		RequestID: "req-unknown-a",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-unknown"},
		Body:      "shared body",
	}
	reqB := reqA
	reqB.RequestID = "req-unknown-b"
	for _, req := range []ProjectInboxRequest{reqA, reqB} {
		if _, created, err := delivery.Submit(ctx, req); err != nil || !created {
			t.Fatalf("Submit %s = created=%v err=%v", req.RequestID, created, err)
		}
	}
	// A：已送达接收端但回执丢失，随后本地无法确定结果，冻结为 unknown。
	link.dropNextReceipt()
	if _, err := delivery.Deliver(ctx, reqA.RequestID); !errors.Is(err, errLCMessageReceiptLost) {
		t.Fatalf("Deliver A lost receipt err = %v", err)
	}
	if lcInboxRowCount(t, receiver) != 1 || link.deliverCount() != 1 {
		t.Fatalf("receiver A rows=%d calls=%d, want 1/1", lcInboxRowCount(t, receiver), link.deliverCount())
	}
	recA, err := delivery.MarkUnknown(ctx, reqA.RequestID, "result uncertain after receipt loss")
	if err != nil || recA.State != ProjectDeliveryUnknown {
		t.Fatalf("MarkUnknown A = %+v err=%v", recA, err)
	}
	// B：从未触达接收端，同样标记为 unknown。
	recB, err := delivery.MarkUnknown(ctx, reqB.RequestID, "result uncertain before send")
	if err != nil || recB.State != ProjectDeliveryUnknown || recB.Attempts != 0 {
		t.Fatalf("MarkUnknown B = %+v err=%v", recB, err)
	}
	calls := link.deliverCount()
	for _, id := range []string{reqA.RequestID, reqB.RequestID} {
		if _, err := delivery.Deliver(ctx, id); !errors.Is(err, ErrProjectDeliveryUnknown) {
			t.Fatalf("Deliver unknown %s err = %v, want frozen", id, err)
		}
	}
	if link.deliverCount() != calls {
		t.Fatalf("unknown auto-resent: calls %d -> %d", calls, link.deliverCount())
	}

	// 逐项查原记录：A 在接收端能查到原收据则采用为 delivered，不重发。
	link.setLookup(true)
	updatedA, found, err := delivery.ReconcileUnknown(ctx, reqA.RequestID)
	if err != nil || !found || updatedA.State != ProjectDeliveryDelivered ||
		updatedA.Receipt.RequestID != reqA.RequestID || updatedA.Receipt.State != ProjectInboxReceived {
		t.Fatalf("ReconcileUnknown A = %+v found=%v err=%v", updatedA, found, err)
	}
	if link.deliverCount() != calls {
		t.Fatalf("reconcile A resent: calls %d -> %d", calls, link.deliverCount())
	}
	// B 查不到接收记录：保持 unknown，不重发，也不平铺转用户待办。
	updatedB, found, err := delivery.ReconcileUnknown(ctx, reqB.RequestID)
	if err != nil || found || updatedB.State != ProjectDeliveryUnknown {
		t.Fatalf("ReconcileUnknown B = %+v found=%v err=%v", updatedB, found, err)
	}
	if link.deliverCount() != calls {
		t.Fatalf("reconcile B resent: calls %d -> %d", calls, link.deliverCount())
	}
	unknownList, err := delivery.ListRecords(ctx, "root-a", ProjectDeliveryUnknown)
	if err != nil || len(unknownList) != 1 || unknownList[0].RequestID != reqB.RequestID {
		t.Fatalf("unknown backlog = %+v err=%v", unknownList, err)
	}
	// 断网时核对返回不可达且保留 unknown；FlushPending 不碰 unknown。
	link.setOnline(false)
	if _, found, err := delivery.ReconcileUnknown(ctx, reqB.RequestID); !errors.Is(err, ErrProjectDeliveryUnavailable) || found {
		t.Fatalf("offline ReconcileUnknown B found=%v err=%v", found, err)
	}
	kept, err := delivery.GetRecord(ctx, reqB.RequestID)
	if err != nil || kept.State != ProjectDeliveryUnknown {
		t.Fatalf("offline reconcile changed B: %+v err=%v", kept, err)
	}
	result, err := delivery.FlushPending(ctx, "root-a")
	if err != nil || result != (ProjectDeliveryResult{}) {
		t.Fatalf("FlushPending with only unknown = %+v err=%v", result, err)
	}
}

func lcMessageReplaySenderIdempotency(t *testing.T) {
	ctx := context.Background()
	sender, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	link := &lcMessageLink{online: true, target: receiver}
	delivery := sender.ProjectDelivery(link)
	req := ProjectInboxRequest{
		RequestID: "req-sender-1",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", SessionKey: "sess-s"},
		Body:      "same sender body", BindingVersion: 1,
	}
	record, created, err := delivery.Submit(ctx, req)
	if err != nil || !created || record.State != ProjectDeliveryPending || record.PayloadHash == "" {
		t.Fatalf("Submit = %+v created=%v err=%v", record, created, err)
	}
	dup, created, err := delivery.Submit(ctx, req)
	if err != nil || created || dup.RequestID != req.RequestID ||
		dup.PayloadHash != record.PayloadHash || !dup.CreatedAt.Equal(record.CreatedAt) {
		t.Fatalf("Submit duplicate = %+v created=%v err=%v", dup, created, err)
	}
	changed := req
	changed.Body = "changed sender body"
	if _, _, err := delivery.Submit(ctx, changed); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("Submit changed body err = %v, want conflict", err)
	}
	sameNew := req
	sameNew.RequestID = "req-sender-2"
	newRecord, created, err := delivery.Submit(ctx, sameNew)
	if err != nil || !created || newRecord.State != ProjectDeliveryPending ||
		newRecord.RequestID != "req-sender-2" || newRecord.PayloadHash != record.PayloadHash {
		t.Fatalf("Submit same-text new request = %+v created=%v err=%v", newRecord, created, err)
	}
	pending, err := delivery.ListRecords(ctx, "root-a", ProjectDeliveryPending)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending sender records = %+v err=%v, want 2", pending, err)
	}
	if receipt, err := delivery.Deliver(ctx, req.RequestID); err != nil || receipt.PayloadHash != record.PayloadHash {
		t.Fatalf("Deliver first = %+v err=%v", receipt, err)
	}
	if receipt, err := delivery.Deliver(ctx, sameNew.RequestID); err != nil || receipt.PayloadHash != record.PayloadHash {
		t.Fatalf("Deliver same-text new = %+v err=%v", receipt, err)
	}
	if got := lcInboxRowCount(t, receiver); got != 2 {
		t.Fatalf("receiver rows for same-text requests = %d, want 2", got)
	}

	// 接收端已存在同请求号不同正文：发送端直接投递收到冲突，冻结 unknown 不自动重发。
	receiverExisting := ProjectInboxRequest{
		RequestID: "req-collide-send",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", SessionKey: "sess-s"},
		Body:      "receiver already stored", BindingVersion: 1,
	}
	if _, _, err := inbox.Receive(ctx, receiverExisting); err != nil {
		t.Fatalf("receiver seed: %v", err)
	}
	conflicting := receiverExisting
	conflicting.Body = "sender different body"
	if _, _, err := delivery.Submit(ctx, conflicting); err != nil {
		t.Fatalf("Submit conflicting: %v", err)
	}
	if _, err := delivery.Deliver(ctx, conflicting.RequestID); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("Deliver conflicting err = %v, want conflict", err)
	}
	record, err = delivery.GetRecord(ctx, conflicting.RequestID)
	if err != nil || record.State != ProjectDeliveryUnknown || record.Attempts != 1 {
		t.Fatalf("conflicting sender record = %+v err=%v, want unknown attempts=1", record, err)
	}
	calls := link.deliverCount()
	if _, err := delivery.Deliver(ctx, conflicting.RequestID); !errors.Is(err, ErrProjectDeliveryUnknown) {
		t.Fatalf("Deliver unknown conflicting err = %v", err)
	}
	if link.deliverCount() != calls {
		t.Fatalf("unknown conflicting was resent: calls %d -> %d", calls, link.deliverCount())
	}

	// 接收端同请求号收据与本地载荷指纹不符：查收据路径与核对路径都拒绝采用。
	lookupExisting := ProjectInboxRequest{
		RequestID: "req-collide-lookup",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", SessionKey: "sess-s"},
		Body:      "receiver lookup body", BindingVersion: 1,
	}
	if _, _, err := inbox.Receive(ctx, lookupExisting); err != nil {
		t.Fatalf("receiver lookup seed: %v", err)
	}
	lookupConflicting := lookupExisting
	lookupConflicting.Body = "sender lookup different body"
	if _, _, err := delivery.Submit(ctx, lookupConflicting); err != nil {
		t.Fatalf("Submit lookup conflicting: %v", err)
	}
	link.setLookup(true)
	calls = link.deliverCount()
	if _, err := delivery.Deliver(ctx, lookupConflicting.RequestID); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("Deliver lookup conflict err = %v, want conflict", err)
	}
	if link.deliverCount() != calls {
		t.Fatalf("lookup conflict should not send: calls %d -> %d", calls, link.deliverCount())
	}
	record, err = delivery.GetRecord(ctx, lookupConflicting.RequestID)
	if err != nil || record.State != ProjectDeliveryUnknown {
		t.Fatalf("lookup conflicting record = %+v err=%v, want unknown", record, err)
	}
	reconciled, found, err := delivery.ReconcileUnknown(ctx, lookupConflicting.RequestID)
	if !errors.Is(err, ErrProjectInboxConflict) || found || reconciled.State != ProjectDeliveryUnknown {
		t.Fatalf("ReconcileUnknown conflict = %+v found=%v err=%v, want unknown+conflict",
			reconciled, found, err)
	}
	if link.deliverCount() != calls {
		t.Fatalf("reconcile conflict resent: calls %d -> %d", calls, link.deliverCount())
	}
	if refreshed, found, err := delivery.RefreshReceipt(ctx, lookupConflicting.RequestID); !errors.Is(err, ErrProjectInboxConflict) || found {
		t.Fatalf("RefreshReceipt conflict = %+v found=%v err=%v, want conflict", refreshed, found, err)
	}
}
