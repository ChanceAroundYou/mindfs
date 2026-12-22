package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMessageQueueBindingVersionIsolation(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)

	enqueue := func(body, session string, version int64) QueuedMessage {
		msg := mqNodeMessage("task-1", "node-1", body)
		msg.TargetSessionKey = session
		msg.BindingVersion = version
		return mustEnqueueMQ(t, q, msg)
	}
	oldV1 := enqueue("old-v1", "session-old", 1)
	newV1 := enqueue("new-v1", "session-new", 2)
	otherSession := enqueue("new-other-session", "session-other", 2)
	preBind := enqueue("pre-bind-v0", "", 0)

	// A delivery for binding version 2 / session-new must never see the old
	// binding version, the old targeted session, or a pre-bind snapshot.
	got, err := q.ListPendingForTarget(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-new", BindingVersion: 2,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget: %v", err)
	}
	if want := []string{"new-v1"}; !mqSameStrings(mqBodies(got), want) {
		t.Fatalf("v2/session-new pending = %v, want %v", mqBodies(got), want)
	}

	next := mustNextMQ(t, q, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-new", BindingVersion: 2,
	})
	if next.ID != newV1.ID || next.Body != "new-v1" {
		t.Fatalf("v2/session-new head = %+v, want new-v1", next)
	}

	// Session key is part of target isolation: a message addressed to the old
	// session cannot be picked for the new session.
	got, err = q.ListPendingForTarget(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-other", BindingVersion: 2,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget other: %v", err)
	}
	if want := []string{"new-other-session"}; !mqSameStrings(mqBodies(got), want) {
		t.Fatalf("v2/session-other pending = %v, want %v", mqBodies(got), want)
	}

	// Old version and pre-bind version remain in their own snapshot.
	got, err = q.ListPendingForTarget(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-old", BindingVersion: 1,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget v1: %v", err)
	}
	if want := []string{"old-v1"}; !mqSameStrings(mqBodies(got), want) {
		t.Fatalf("v1 pending = %v, want %v", mqBodies(got), want)
	}
	got, err = q.ListPendingForTarget(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-any", BindingVersion: 0,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget v0: %v", err)
	}
	if want := []string{"pre-bind-v0"}; !mqSameStrings(mqBodies(got), want) {
		t.Fatalf("v0 pending = %v, want %v", mqBodies(got), want)
	}
	if oldV1.ID == "" || preBind.ID == "" || otherSession.ID == "" {
		t.Fatal("fixture enqueue returned empty ID")
	}

	// Stale confirmation cannot acknowledge a message under the new binding.
	ok, err := q.ConfirmConsumed(ctx, oldV1.ID, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-old", BindingVersion: 2,
	})
	if err != nil || ok {
		t.Fatalf("stale ConfirmConsumed = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestMessageQueueClearTargetOnUnbind(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)

	mustEnqueueMQ(t, q, mqNodeMessage("task-1", "node-1", "n1-v1"))
	mustEnqueueMQ(t, q, mqNodeMessage("task-1", "node-1", "n1-v1b"))
	mustEnqueueMQ(t, q, mqNodeMessage("task-1", "node-2", "n2-v1"))
	mustEnqueueMQ(t, q, mqRouterMessage("task-1", "router-v1"))
	mustEnqueueMQ(t, q, mqNodeMessage("task-2", "node-1", "other-task"))

	removed, err := q.ClearTarget(ctx, mqTarget("task-1", MessageTargetNode, "node-1", ""))
	if err != nil {
		t.Fatalf("ClearTarget node: %v", err)
	}
	if removed != 2 {
		t.Fatalf("ClearTarget node removed = %d, want 2", removed)
	}
	pending, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending task-1: %v", err)
	}
	if want := []string{"n2-v1", "router-v1"}; !mqSameStrings(mqBodies(pending), want) {
		t.Fatalf("task-1 pending after node clear = %v, want %v", mqBodies(pending), want)
	}

	removed, err = q.ClearTarget(ctx, mqTarget("task-1", MessageTargetRouter, "", ""))
	if err != nil {
		t.Fatalf("ClearTarget router: %v", err)
	}
	if removed != 1 {
		t.Fatalf("ClearTarget router removed = %d, want 1", removed)
	}
	otherTask, err := q.ListPending(ctx, "task-2")
	if err != nil {
		t.Fatalf("ListPending task-2: %v", err)
	}
	if want := []string{"other-task"}; !mqSameStrings(mqBodies(otherTask), want) {
		t.Fatalf("task-2 pending after task-1 clear = %v, want %v", mqBodies(otherTask), want)
	}

	if _, err := q.ClearTarget(ctx, mqTarget("task-1", "bogus", "", "")); !errors.Is(err, ErrQueuedMessageInvalid) {
		t.Fatalf("ClearTarget invalid kind error = %v, want ErrQueuedMessageInvalid", err)
	}
	if _, err := q.ClearTarget(ctx, mqTarget("task-1", MessageTargetRouter, "node-1", "")); !errors.Is(err, ErrQueuedMessageInvalid) {
		t.Fatalf("ClearTarget router with node error = %v, want ErrQueuedMessageInvalid", err)
	}
}

func TestMessageQueueClearStaleOnSessionSwitch(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)

	enqueue := func(node, body, session string, version int64) QueuedMessage {
		msg := mqNodeMessage("task-1", node, body)
		msg.TargetSessionKey = session
		msg.BindingVersion = version
		return mustEnqueueMQ(t, q, msg)
	}
	enqueue("node-1", "old-version", "", 1)
	enqueue("node-1", "old-session", "session-old", 2)
	enqueue("node-1", "keep-any-session", "", 2)
	enqueue("node-1", "keep-current-session", "session-new", 2)
	enqueue("node-2", "other-node-old", "session-old", 1)
	router := mqRouterMessage("task-1", "router-old")
	router.TargetSessionKey = "session-old"
	router.BindingVersion = 1
	mustEnqueueMQ(t, q, router)

	removed, err := q.ClearStale(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-new", BindingVersion: 2,
	})
	if err != nil {
		t.Fatalf("ClearStale: %v", err)
	}
	if removed != 2 {
		t.Fatalf("ClearStale removed = %d, want 2", removed)
	}
	pending, err := q.ListPendingForTarget(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-new", BindingVersion: 2,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget node-1: %v", err)
	}
	want := []string{"keep-any-session", "keep-current-session"}
	if !mqSameStrings(mqBodies(pending), want) {
		t.Fatalf("node-1 pending after ClearStale = %v, want %v", mqBodies(pending), want)
	}

	// Other targets are untouched.
	all, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	wantAll := []string{"keep-any-session", "keep-current-session", "other-node-old", "router-old"}
	if !mqSameStrings(mqBodies(all), wantAll) {
		t.Fatalf("all pending after ClearStale = %v, want %v", mqBodies(all), wantAll)
	}

	// Clearing with an empty current session drops non-empty session targets.
	removed, err = q.ClearStale(ctx, MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "", BindingVersion: 2,
	})
	if err != nil {
		t.Fatalf("ClearStale empty session: %v", err)
	}
	if removed != 1 {
		t.Fatalf("ClearStale empty session removed = %d, want 1", removed)
	}
}

func TestMessageQueueClearTask(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)
	mustEnqueueMQ(t, q, mqNodeMessage("task-1", "node-1", "t1"))
	mustEnqueueMQ(t, q, mqRouterMessage("task-1", "t1r"))
	mustEnqueueMQ(t, q, mqNodeMessage("task-2", "node-1", "t2"))

	removed, err := q.ClearTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ClearTask: %v", err)
	}
	if removed != 2 {
		t.Fatalf("ClearTask removed = %d, want 2", removed)
	}
	remaining, err := q.ListPending(ctx, "")
	if err != nil {
		t.Fatalf("ListPending all: %v", err)
	}
	if want := []string{"t2"}; !mqSameStrings(mqBodies(remaining), want) {
		t.Fatalf("remaining = %v, want %v", mqBodies(remaining), want)
	}
	if _, err := q.ClearTask(ctx, "  "); !errors.Is(err, ErrQueuedMessageInvalid) {
		t.Fatalf("ClearTask empty error = %v, want ErrQueuedMessageInvalid", err)
	}
}

func TestMessageQueueTransactionIntegration(t *testing.T) {
	ctx := context.Background()
	tasks, q := newMessageQueueTestStore(t)

	// Rolled-back enqueue leaves no pending message.
	tx, err := tasks.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, _, err := q.WithTx(tx).Enqueue(ctx, mqNodeMessage("task-1", "node-1", "rolled-back")); err != nil {
		t.Fatalf("tx Enqueue: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	pending, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending after rollback: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("rolled-back message persisted: %+v", pending)
	}

	// Committed enqueue is visible after commit.
	tx, err = tasks.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	seed := mqNodeMessage("task-1", "node-1", "seed")
	seedStored, _, err := q.WithTx(tx).Enqueue(ctx, seed)
	if err != nil {
		t.Fatalf("tx Enqueue seed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	target := mqTarget("task-1", MessageTargetNode, "node-1", "session-1")
	if got := mustNextMQ(t, q, target); got.ID != seedStored.ID {
		t.Fatalf("committed head ID = %q, want %q", got.ID, seedStored.ID)
	}

	// Confirm+enqueue inside one transaction: rollback preserves both sides.
	tx, err = tasks.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	qtx := q.WithTx(tx)
	conflicted, err := qtx.ConfirmConsumed(ctx, seedStored.ID, target)
	if err != nil || !conflicted {
		t.Fatalf("tx ConfirmConsumed = (%v, %v), want (true, nil)", conflicted, err)
	}
	followUp, _, err := qtx.Enqueue(ctx, mqNodeMessage("task-1", "node-1", "follow-up"))
	if err != nil {
		t.Fatalf("tx Enqueue follow-up: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback combined: %v", err)
	}
	pending, err = q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending after combined rollback: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != seedStored.ID {
		t.Fatalf("combined rollback pending = %+v, want seed only", pending)
	}

	// Same combined writes committed together.
	tx, err = tasks.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	qtx = q.WithTx(tx)
	if ok, err := qtx.ConfirmConsumed(ctx, seedStored.ID, target); err != nil || !ok {
		t.Fatalf("tx ConfirmConsumed commit = (%v, %v), want (true, nil)", ok, err)
	}
	if _, _, err := qtx.Enqueue(ctx, mqNodeMessage("task-1", "node-1", "follow-up")); err != nil {
		t.Fatalf("tx Enqueue follow-up commit: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit combined: %v", err)
	}
	pending, err = q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending after combined commit: %v", err)
	}
	if want := []string{"follow-up"}; !mqSameStrings(mqBodies(pending), want) {
		t.Fatalf("combined commit pending = %v, want %v", mqBodies(pending), want)
	}
	if followUp.ID == "" {
		t.Fatal("follow-up ID empty")
	}

	// TaskStore accessors expose the same store and transaction bridge.
	accessorSeed, created, err := tasks.MessageQueue().Enqueue(ctx, mqNodeMessage("task-2", "node-2", "via-accessor"))
	if err != nil || !created {
		t.Fatalf("TaskStore.MessageQueue Enqueue = (%v, %v)", created, err)
	}
	tx, err = tasks.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx for accessor: %v", err)
	}
	accessorTx, created, err := tasks.MessageQueueTx(tx).Enqueue(ctx, mqNodeMessage("task-2", "node-2", "via-accessor-tx"))
	if err != nil || !created {
		t.Fatalf("TaskStore.MessageQueueTx Enqueue = (%v, %v)", created, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit accessor: %v", err)
	}
	task2Pending, err := q.ListPending(ctx, "task-2")
	if err != nil {
		t.Fatalf("ListPending task-2: %v", err)
	}
	if want := []string{"via-accessor", "via-accessor-tx"}; !mqSameStrings(mqBodies(task2Pending), want) {
		t.Fatalf("task-2 accessor pending = %v, want %v", mqBodies(task2Pending), want)
	}
	if task2Pending[0].ID != accessorSeed.ID || task2Pending[1].ID != accessorTx.ID {
		t.Fatalf("accessor IDs = [%q %q], want [%q %q]", task2Pending[0].ID, task2Pending[1].ID, accessorSeed.ID, accessorTx.ID)
	}

	// ClearTarget is transactional too.
	tx, err = tasks.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx clear: %v", err)
	}
	removed, err := q.WithTx(tx).ClearTarget(ctx, mqTarget("task-2", MessageTargetNode, "node-2", ""))
	if err != nil || removed != 2 {
		t.Fatalf("tx ClearTarget = (%d, %v), want (2, nil)", removed, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback clear: %v", err)
	}
	stillThere, err := q.ListPending(ctx, "task-2")
	if err != nil {
		t.Fatalf("ListPending after clear rollback: %v", err)
	}
	if len(stillThere) != 2 {
		t.Fatalf("ClearTarget rollback removed rows: %+v", stillThere)
	}

	// CreatedAt supplied by caller is preserved in UTC for migration/replay.
	explicit := time.Date(2026, 12, 17, 8, 30, 0, 5, time.FixedZone("UTC+8", 8*3600))
	msg := mqNodeMessage("task-3", "node-1", "explicit time")
	msg.CreatedAt = explicit
	stored, created, err := q.Enqueue(ctx, msg)
	if err != nil || !created {
		t.Fatalf("explicit-time Enqueue = (%v, %v)", created, err)
	}
	if !stored.CreatedAt.Equal(explicit) || stored.CreatedAt.Location() != time.UTC {
		t.Fatalf("stored CreatedAt = %v, want UTC %v", stored.CreatedAt, explicit.UTC())
	}
}
