package kanban

import (
	"context"
	"errors"
	"testing"
)

func lcMessageReplayQueueAndOrdinarySession(t *testing.T) {
	ctx := context.Background()
	_, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	q := receiver.MessageQueue()

	// 预置同幂等键、不同正文的队列行：收件请求入队冲突时整笔事务回滚，不留收件行。
	if _, _, err := q.Enqueue(ctx, QueuedMessage{
		RootID: "root-a", TaskID: "task-queue", TargetKind: MessageTargetRouter,
		Body: "old queue body", IdempotencyKey: "request:req-q-conflict",
	}); err != nil {
		t.Fatalf("seed queue row: %v", err)
	}
	bad := ProjectInboxRequest{
		RequestID: "req-q-conflict",
		Scope:     ProjectInboxScope{RootID: "root-a", TaskID: "task-queue"},
		Body:      "new conflicting body",
		Queue:     &QueuedMessage{TargetKind: MessageTargetRouter},
	}
	if _, _, err := inbox.Receive(ctx, bad); !errors.Is(err, ErrProjectInboxConflict) ||
		!errors.Is(err, ErrQueuedMessageConflict) {
		t.Fatalf("queue conflict err = %v, want inbox+queue conflict", err)
	}
	if _, err := inbox.GetReceipt(ctx, bad.RequestID); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("rolled back receipt err = %v, want not found", err)
	}
	if got := lcInboxRowCount(t, receiver); got != 0 {
		t.Fatalf("inbox rows after queue conflict = %d, want 0", got)
	}
	kept, err := q.FetchByIdempotencyKey(ctx, "task-queue", "request:req-q-conflict")
	if err != nil || kept.Body != "old queue body" {
		t.Fatalf("existing queue row changed: %+v err=%v", kept, err)
	}

	req := ProjectInboxRequest{
		RequestID: "req-q-1",
		Scope:     ProjectInboxScope{RootID: "root-a", TaskID: "task-queue-valid"},
		Body:      "task message body", PayloadJSON: `{"agent":"x"}`,
		Queue: &QueuedMessage{TargetKind: MessageTargetRouter},
	}
	receipt, created, err := inbox.Receive(ctx, req)
	if err != nil || !created || receipt.QueueMessageID == "" || receipt.TaskID != "task-queue-valid" {
		t.Fatalf("Receive task request = %+v created=%v err=%v", receipt, created, err)
	}
	queued, err := q.FetchByIdempotencyKey(ctx, "task-queue-valid", "request:req-q-1")
	if err != nil || queued.ID != receipt.QueueMessageID || queued.Body != req.Body ||
		queued.PayloadJSON != req.PayloadJSON {
		t.Fatalf("queue row = %+v err=%v", queued, err)
	}
	routerTarget := MessageTarget{TaskID: "task-queue-valid", Kind: MessageTargetRouter}
	if pending, err := q.ListPendingForTarget(ctx, routerTarget); err != nil || len(pending) != 1 {
		t.Fatalf("pending after Receive = %+v err=%v", pending, err)
	}
	dup, created, err := inbox.Receive(ctx, req)
	if err != nil || created || dup.RequestID != req.RequestID {
		t.Fatalf("retransmit = %+v created=%v err=%v", dup, created, err)
	}

	// 调用方事务回滚：收件状态与队列删除同事务回滚，不产生半消费。
	target := ProjectInboxTarget{RootID: "root-a", TaskID: "task-queue-valid", BindingVersion: 0}
	tx, err := receiver.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, transitioned, err := inbox.WithTx(tx).Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-rollback", Target: target,
	}); err != nil || !transitioned {
		_ = tx.Rollback()
		t.Fatalf("Consume in caller tx = transitioned=%v err=%v", transitioned, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if got, err := inbox.GetReceipt(ctx, req.RequestID); err != nil || got.State != ProjectInboxReceived {
		t.Fatalf("receipt after rollback = %+v err=%v, want received", got, err)
	}
	if pending, err := q.ListPendingForTarget(ctx, routerTarget); err != nil || len(pending) != 1 {
		t.Fatalf("queue after rollback = %+v err=%v, want pending", pending, err)
	}

	consumed, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-q-1", Target: target,
	})
	if err != nil || !transitioned || consumed.QueueMessageID == "" {
		t.Fatalf("Consume task request = %+v transitioned=%v err=%v", consumed, transitioned, err)
	}
	if _, err := q.GetMessage(ctx, receipt.QueueMessageID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("queue row after Consume err = %v, want gone", err)
	}
	post, created, err := inbox.Receive(ctx, req)
	if err != nil || created || post.State != ProjectInboxConsumed {
		t.Fatalf("post-consume retransmit = %+v created=%v err=%v", post, created, err)
	}
	if pending, err := q.ListPendingForTarget(ctx, routerTarget); err != nil || len(pending) != 0 {
		t.Fatalf("queue recreated by retransmit: %+v err=%v", pending, err)
	}

	sessionReq := ProjectInboxRequest{
		RequestID: "req-session-1",
		Scope:     ProjectInboxScope{RootID: "root-a", SessionKey: "sess-ordinary"},
		Body:      "ordinary session message",
	}
	sessionReceipt, created, err := inbox.Receive(ctx, sessionReq)
	if err != nil || !created || sessionReceipt.TaskID != "" ||
		sessionReceipt.SessionKey != "sess-ordinary" || sessionReceipt.QueueMessageID != "" {
		t.Fatalf("ordinary session Receive = %+v created=%v err=%v", sessionReceipt, created, err)
	}
	var storedTaskID string
	if err := receiver.db.QueryRow(
		`SELECT task_id FROM project_inbox_messages WHERE request_id=?`, sessionReq.RequestID,
	).Scan(&storedTaskID); err != nil || storedTaskID != "" {
		t.Fatalf("ordinary session stored task_id=%q err=%v, want empty", storedTaskID, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: sessionReq.RequestID, TurnID: "turn-session-1",
		Target: ProjectInboxTarget{RootID: "root-a", SessionKey: "sess-ordinary", BindingVersion: 0},
	}); err != nil || !transitioned {
		t.Fatalf("ordinary session Consume transitioned=%v err=%v", transitioned, err)
	}
	if _, _, err := inbox.Receive(ctx, ProjectInboxRequest{
		RequestID: "req-session-queue",
		Scope:     ProjectInboxScope{RootID: "root-a", SessionKey: "sess-ordinary"},
		Body:      "must not attach queue without task",
		Queue:     &QueuedMessage{TargetKind: MessageTargetRouter, TaskID: "task-fabricated"},
	}); !errors.Is(err, ErrProjectInboxInvalid) {
		t.Fatalf("ordinary session queue err = %v, want invalid", err)
	}
	if _, _, err := inbox.Receive(ctx, ProjectInboxRequest{
		RequestID: "req-no-scope", Scope: ProjectInboxScope{RootID: "root-a"}, Body: "x",
	}); !errors.Is(err, ErrProjectInboxInvalid) {
		t.Fatalf("missing scope err = %v, want invalid", err)
	}
	if revoked, err := inbox.RevokeScope(ctx,
		ProjectInboxScope{RootID: "root-a", SessionKey: "sess-ordinary"}, "session ended"); err != nil || revoked != 1 {
		t.Fatalf("RevokeScope ordinary session revoked=%d err=%v, want 1", revoked, err)
	}
	if got, err := inbox.GetReceipt(ctx, sessionReq.RequestID); err != nil || got.State != ProjectInboxRevoked {
		t.Fatalf("ordinary session receipt after RevokeScope = %+v err=%v", got, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: sessionReq.RequestID, TurnID: "turn-session-2",
		Target: ProjectInboxTarget{RootID: "root-a", SessionKey: "sess-ordinary", BindingVersion: 0},
	}); !errors.Is(err, ErrProjectInboxRevoked) || transitioned {
		t.Fatalf("post-revoke ordinary Consume transitioned=%v err=%v", transitioned, err)
	}
	var taskCount int
	if err := receiver.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&taskCount); err != nil || taskCount != 0 {
		t.Fatalf("ordinary session fabricated tasks: count=%d err=%v", taskCount, err)
	}
}

func lcMessageReplayTargetRebind(t *testing.T) {
	ctx := context.Background()
	_, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	q := receiver.MessageQueue()
	oldSession, newSession := "sess-old", "sess-new"
	req := ProjectInboxRequest{
		RequestID: "req-rebind-1",
		Scope: ProjectInboxScope{
			RootID: "root-a", ProjectID: "proj-a", TaskID: "task-rebind", SessionKey: oldSession,
		},
		Body: "bound to old session", BindingVersion: 1,
		Queue: &QueuedMessage{
			TargetKind: MessageTargetNode, RunflowID: "rf-1", NodeID: "node-1",
			NodeRunID: "attempt-1", TargetSessionKey: oldSession, BindingVersion: 1,
		},
	}
	receipt, created, err := inbox.Receive(ctx, req)
	if err != nil || !created || receipt.BindingVersion != 1 || receipt.QueueMessageID == "" {
		t.Fatalf("Receive rebind request = %+v created=%v err=%v", receipt, created, err)
	}
	oldQueueTarget := MessageTarget{
		TaskID: "task-rebind", Kind: MessageTargetNode, RunflowID: "rf-1",
		NodeID: "node-1", SessionKey: oldSession, BindingVersion: 1,
	}
	newQueueTarget := oldQueueTarget
	newQueueTarget.SessionKey = newSession
	newQueueTarget.BindingVersion = 2
	if pending, err := q.ListPendingForTarget(ctx, oldQueueTarget); err != nil || len(pending) != 1 {
		t.Fatalf("old target pending = %+v err=%v", pending, err)
	}
	if pending, err := q.ListPendingForTarget(ctx, newQueueTarget); err != nil || len(pending) != 0 {
		t.Fatalf("new target must not see old binding: %+v err=%v", pending, err)
	}

	// 同请求号改投新绑定视为异文，拒绝重开工；原请求重传只返回原收据。
	moved := req
	moved.Scope.SessionKey = newSession
	moved.BindingVersion = 2
	moved.Queue = &QueuedMessage{
		TargetKind: MessageTargetNode, RunflowID: "rf-1", NodeID: "node-1",
		NodeRunID: "attempt-1", TargetSessionKey: newSession, BindingVersion: 2,
	}
	if _, _, err := inbox.Receive(ctx, moved); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("same request id moved to new binding err = %v, want conflict", err)
	}
	same, created, err := inbox.Receive(ctx, req)
	if err != nil || created || same.SessionKey != oldSession || same.State != ProjectInboxReceived {
		t.Fatalf("original retransmit = %+v created=%v err=%v", same, created, err)
	}
	newInboxTarget := ProjectInboxTarget{
		RootID: "root-a", ProjectID: "proj-a", TaskID: "task-rebind",
		SessionKey: newSession, BindingVersion: 2,
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-new", Target: newInboxTarget,
	}); !errors.Is(err, ErrProjectInboxTargetMismatch) || transitioned {
		t.Fatalf("new binding Consume = transitioned=%v err=%v, want mismatch", transitioned, err)
	}
	if got, err := inbox.GetReceipt(ctx, req.RequestID); err != nil ||
		got.State != ProjectInboxReceived || got.TurnID != "" {
		t.Fatalf("receipt after mismatched consume = %+v err=%v", got, err)
	}
	if pending, err := q.ListPendingForTarget(ctx, oldQueueTarget); err != nil || len(pending) != 1 {
		t.Fatalf("old queue row changed after mismatch: %+v err=%v", pending, err)
	}

	oldInboxTarget := ProjectInboxTarget{
		RootID: "root-a", ProjectID: "proj-a", TaskID: "task-rebind",
		SessionKey: oldSession, BindingVersion: 1,
	}
	consumed, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-old", Target: oldInboxTarget,
	})
	if err != nil || !transitioned || consumed.TurnID != "turn-old" {
		t.Fatalf("old target Consume = %+v transitioned=%v err=%v", consumed, transitioned, err)
	}
	if pending, err := q.ListPendingForTarget(ctx, oldQueueTarget); err != nil || len(pending) != 0 {
		t.Fatalf("old queue row not consumed with receipt: %+v err=%v", pending, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-new-2", Target: newInboxTarget,
	}); !errors.Is(err, ErrProjectInboxTargetMismatch) || transitioned {
		t.Fatalf("post-consume new binding = transitioned=%v err=%v, want mismatch", transitioned, err)
	}
}
