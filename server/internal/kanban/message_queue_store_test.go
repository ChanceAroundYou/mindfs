package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	rootfs "mindfs/server/internal/fs"
)

func newMessageQueueTestStore(t *testing.T) (*TaskStore, *MessageQueueStore) {
	t.Helper()
	root := rootfs.NewRootInfo("mq-root", "mq-root", t.TempDir())
	tasks, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = tasks.Close() })
	return tasks, NewMessageQueueStore(tasks.db)
}

func mqNodeMessage(taskID, nodeID, body string) QueuedMessage {
	return QueuedMessage{
		RootID:         "root-1",
		TaskID:         taskID,
		RunflowID:      "rf-1",
		TargetKind:     MessageTargetNode,
		NodeID:         nodeID,
		Body:           body,
		IdempotencyKey: "idem:" + taskID + ":" + nodeID + ":" + body,
		BindingVersion: 1,
	}
}

func mqRouterMessage(taskID, body string) QueuedMessage {
	return QueuedMessage{
		RootID:         "root-1",
		TaskID:         taskID,
		TargetKind:     MessageTargetRouter,
		Body:           body,
		IdempotencyKey: "idem:" + taskID + ":router:" + body,
		BindingVersion: 1,
	}
}

func mqTarget(taskID, kind, nodeID, sessionKey string) MessageTarget {
	runID := ""
	if kind == MessageTargetNode {
		runID = "rf-1"
	}
	return MessageTarget{RunflowID: runID,
		TaskID:         taskID,
		Kind:           kind,
		NodeID:         nodeID,
		SessionKey:     sessionKey,
		BindingVersion: 1,
	}
}

func mustEnqueueMQ(t *testing.T, q *MessageQueueStore, msg QueuedMessage) QueuedMessage {
	t.Helper()
	got, created, err := q.Enqueue(context.Background(), msg)
	if err != nil {
		t.Fatalf("Enqueue(%q): %v", msg.Body, err)
	}
	if !created {
		t.Fatalf("Enqueue(%q) created=false, want true", msg.Body)
	}
	return got
}

func mustNextMQ(t *testing.T, q *MessageQueueStore, target MessageTarget) *QueuedMessage {
	t.Helper()
	msg, err := q.NextPending(context.Background(), target)
	if err != nil {
		t.Fatalf("NextPending: %v", err)
	}
	if msg == nil {
		t.Fatalf("NextPending returned nil for target %+v", target)
	}
	return msg
}

func mustConfirmMQ(t *testing.T, q *MessageQueueStore, id string, target MessageTarget) {
	t.Helper()
	ok, err := q.ConfirmConsumed(context.Background(), id, target)
	if err != nil {
		t.Fatalf("ConfirmConsumed(%q): %v", id, err)
	}
	if !ok {
		t.Fatalf("ConfirmConsumed(%q) = false, want true", id)
	}
}

func TestMessageQueueDDLIsIdempotent(t *testing.T) {
	tasks, _ := newMessageQueueTestStore(t)
	if _, err := tasks.db.Exec(messageQueueDDL); err != nil {
		t.Fatalf("second apply messageQueueDDL: %v", err)
	}
}

func TestMessageQueueEnqueueIsIdempotentWithStableID(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)

	msg := mqNodeMessage("task-1", "node-1", "first body")
	first, created, err := q.Enqueue(ctx, msg)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if !created {
		t.Fatal("first Enqueue created=false, want true")
	}
	if !strings.HasPrefix(first.ID, "qmsg_") {
		t.Fatalf("stable delivery ID = %q, want qmsg_ prefix", first.ID)
	}
	if first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("missing generated fields: %+v", first)
	}

	retry := msg
	retry.ID = "would-be-new-id"
	retry.CreatedAt = first.CreatedAt.Add(time.Hour)
	second, created, err := q.Enqueue(ctx, retry)
	if err != nil {
		t.Fatalf("retry Enqueue: %v", err)
	}
	if created {
		t.Fatal("retry Enqueue created=true, want false")
	}
	if second.ID != first.ID {
		t.Fatalf("retry ID = %q, want stable original %q", second.ID, first.ID)
	}
	if !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("retry CreatedAt = %v, want original %v", second.CreatedAt, first.CreatedAt)
	}

	conflict := msg
	conflict.Body = "different body"
	_, created, err = q.Enqueue(ctx, conflict)
	if created {
		t.Fatal("conflicting Enqueue created=true, want false")
	}
	if !errors.Is(err, ErrQueuedMessageConflict) {
		t.Fatalf("conflicting Enqueue error = %v, want ErrQueuedMessageConflict", err)
	}

	pending, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != first.ID || pending[0].Body != "first body" {
		t.Fatalf("pending after idempotent retries = %+v", pending)
	}

	// Idempotency is scoped to a task: same key in another task enqueues independently.
	otherTask := msg
	otherTask.TaskID = "task-2"
	other, created, err := q.Enqueue(ctx, otherTask)
	if err != nil {
		t.Fatalf("other-task Enqueue: %v", err)
	}
	if !created || other.ID == first.ID {
		t.Fatalf("other-task Enqueue = (%q, %v), want new row", other.ID, created)
	}

	// A new key with the same payload is a new delivery.
	another := msg
	another.IdempotencyKey = "another-key"
	anotherMsg, created, err := q.Enqueue(ctx, another)
	if err != nil || !created || anotherMsg.ID == first.ID {
		t.Fatalf("distinct-key Enqueue = (%q, %v, %v), want new row", anotherMsg.ID, created, err)
	}
}

func TestMessageQueueEnqueueValidation(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)

	valid := mqNodeMessage("task-1", "node-1", "body")
	cases := []struct {
		name   string
		mutate func(*QueuedMessage)
	}{
		{"missing root", func(m *QueuedMessage) { m.RootID = "  " }},
		{"missing task", func(m *QueuedMessage) { m.TaskID = "" }},
		{"unknown kind", func(m *QueuedMessage) { m.TargetKind = "broadcast" }},
		{"node target missing node", func(m *QueuedMessage) { m.NodeID = " " }},
		{"router target with node", func(m *QueuedMessage) {
			m.TargetKind = MessageTargetRouter
			m.NodeID = "node-1"
		}},
		{"empty body", func(m *QueuedMessage) { m.Body = " \n\t " }},
		{"missing idempotency key", func(m *QueuedMessage) { m.IdempotencyKey = "" }},
		{"negative binding version", func(m *QueuedMessage) { m.BindingVersion = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := valid
			msg.IdempotencyKey = "validation-" + tc.name
			tc.mutate(&msg)
			_, _, err := q.Enqueue(ctx, msg)
			if err == nil {
				t.Fatal("Enqueue error = nil, want validation error")
			}
			if !errors.Is(err, ErrQueuedMessageInvalid) {
				t.Fatalf("Enqueue error = %v, want ErrQueuedMessageInvalid", err)
			}
		})
	}
	pending, err := q.ListPending(ctx, "")
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("invalid messages persisted: %+v", pending)
	}
}

func TestMessageQueueFIFOPerTarget(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)
	sameTime := time.Date(2026, 12, 19, 10, 0, 0, 123456789, time.UTC)

	for _, body := range []string{"a1", "a2", "a3"} {
		msg := mqNodeMessage("task-1", "node-a", body)
		msg.CreatedAt = sameTime // force row-order tiebreak, not clock tiebreak
		mustEnqueueMQ(t, q, msg)
	}
	for _, body := range []string{"b1", "b2"} {
		msg := mqNodeMessage("task-1", "node-b", body)
		msg.CreatedAt = sameTime
		mustEnqueueMQ(t, q, msg)
	}
	mustEnqueueMQ(t, q, mqRouterMessage("task-1", "r1"))
	mustEnqueueMQ(t, q, mqRouterMessage("task-1", "r2"))
	mustEnqueueMQ(t, q, mqNodeMessage("task-2", "node-a", "t2-1"))

	targetA := mqTarget("task-1", MessageTargetNode, "node-a", "session-a")
	first := mustNextMQ(t, q, targetA)
	if first.Body != "a1" {
		t.Fatalf("first node-a body = %q, want a1", first.Body)
	}
	// Without confirmation the same head is returned: delivery is at-least-once.
	again := mustNextMQ(t, q, targetA)
	if again.ID != first.ID || again.Body != "a1" {
		t.Fatalf("head before confirm = (%q, %q), want a1", again.ID, again.Body)
	}
	mustConfirmMQ(t, q, first.ID, targetA)

	second := mustNextMQ(t, q, targetA)
	if second.Body != "a2" {
		t.Fatalf("second node-a body = %q, want a2", second.Body)
	}
	mustConfirmMQ(t, q, second.ID, targetA)

	third := mustNextMQ(t, q, targetA)
	if third.Body != "a3" {
		t.Fatalf("third node-a body = %q, want a3", third.Body)
	}
	mustConfirmMQ(t, q, third.ID, targetA)
	done, err := q.NextPending(ctx, targetA)
	if err != nil {
		t.Fatalf("NextPending empty: %v", err)
	}
	if done != nil {
		t.Fatalf("NextPending after consuming all = %+v, want nil", done)
	}

	targetB := mqTarget("task-1", MessageTargetNode, "node-b", "session-b")
	for _, want := range []string{"b1", "b2"} {
		msg := mustNextMQ(t, q, targetB)
		if msg.Body != want {
			t.Fatalf("node-b head = %q, want %q", msg.Body, want)
		}
		mustConfirmMQ(t, q, msg.ID, targetB)
	}

	routerTarget := mqTarget("task-1", MessageTargetRouter, "", "session-r")
	nextRouter := mustNextMQ(t, q, routerTarget)
	if nextRouter.Body != "r1" {
		t.Fatalf("router head = %q, want r1", nextRouter.Body)
	}
	mustConfirmMQ(t, q, nextRouter.ID, routerTarget)

	// Lists preserve FIFO and do not leak across tasks.
	task1Pending, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending task-1: %v", err)
	}
	if got, want := mqBodies(task1Pending), []string{"r2"}; !mqSameStrings(got, want) {
		t.Fatalf("task-1 pending bodies = %v, want %v", got, want)
	}
	task2Pending, err := q.ListPending(ctx, "task-2")
	if err != nil {
		t.Fatalf("ListPending task-2: %v", err)
	}
	if got, want := mqBodies(task2Pending), []string{"t2-1"}; !mqSameStrings(got, want) {
		t.Fatalf("task-2 pending bodies = %v, want %v", got, want)
	}
	allPending, err := q.ListPending(ctx, "")
	if err != nil {
		t.Fatalf("ListPending all: %v", err)
	}
	if got, want := mqBodies(allPending), []string{"r2", "t2-1"}; !mqSameStrings(got, want) {
		t.Fatalf("all pending bodies = %v, want %v", got, want)
	}
}

func TestMessageQueueRestartRecovery(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mq-restart-root", "mq-restart-root", t.TempDir())

	tasks1, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("first NewTaskStore: %v", err)
	}
	q1 := NewMessageQueueStore(tasks1.db)
	target := mqTarget("task-1", MessageTargetNode, "node-1", "session-1")
	m1 := mustEnqueueMQ(t, q1, mqNodeMessage("task-1", "node-1", "one"))
	m2 := mustEnqueueMQ(t, q1, mqNodeMessage("task-1", "node-1", "two"))
	m3 := mustEnqueueMQ(t, q1, mqNodeMessage("task-1", "node-1", "three"))
	mustConfirmMQ(t, q1, m1.ID, target)
	if err := tasks1.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}

	tasks2, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = tasks2.Close() })
	q2 := NewMessageQueueStore(tasks2.db)
	pending, err := q2.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending after restart: %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending after restart = %d rows, want 2", len(pending))
	}
	if pending[0].ID != m2.ID || pending[1].ID != m3.ID {
		t.Fatalf("recovered IDs = [%s %s], want [%s %s]", pending[0].ID, pending[1].ID, m2.ID, m3.ID)
	}
	if pending[0].Body != "two" || !pending[0].CreatedAt.Equal(m2.CreatedAt) {
		t.Fatalf("recovered head = %+v, want m2 %+v", pending[0], m2)
	}
	next := mustNextMQ(t, q2, target)
	if next.ID != m2.ID || next.Body != "two" {
		t.Fatalf("NextPending after restart = %+v, want m2", next)
	}
	mustConfirmMQ(t, q2, next.ID, target)
	last := mustNextMQ(t, q2, target)
	if last.ID != m3.ID {
		t.Fatalf("second NextPending after restart = %q, want %q", last.ID, m3.ID)
	}
}

func mqBodies(msgs []QueuedMessage) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Body
	}
	return out
}

func mqSameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestMessageQueueRunflowIsolation(t *testing.T) {
	_, q := newMessageQueueTestStore(t)
	ctx := t.Context()
	m := mqNodeMessage("task", "shared", "old")
	m.TargetSessionKey = "same-session"
	old := mustEnqueueMQ(t, q, m)
	m.RunflowID = "rf-2"
	m.IdempotencyKey = "second"
	m.Body = "new"
	current := mustEnqueueMQ(t, q, m)
	target := mqTarget("task", MessageTargetNode, "shared", "same-session")
	target.RunflowID = "rf-2"
	if got := mustNextMQ(t, q, target); got.ID != current.ID {
		t.Errorf("next returned %s from %s", got.Body, got.RunflowID)
	}
	if got, err := q.ListPendingForTarget(ctx, target); err != nil || len(got) != 1 || got[0].ID != current.ID {
		t.Errorf("list returned %d rows, err=%v", len(got), err)
	}
	if ok, err := q.ConfirmConsumed(ctx, old.ID, target); ok || err != nil {
		t.Fatalf("confirmed old graph: %v %v", ok, err)
	}
	target.BindingVersion++
	if n, err := q.ClearStale(ctx, target); n != 1 || err != nil {
		t.Fatalf("stale cleared %d: %v", n, err)
	}
	m.IdempotencyKey = "third"
	m.BindingVersion = target.BindingVersion
	mustEnqueueMQ(t, q, m)
	if n, err := q.ClearTarget(ctx, target); n != 1 || err != nil {
		t.Fatalf("unbind cleared %d: %v", n, err)
	}
	target.RunflowID = "rf-1"
	target.BindingVersion--
	if got := mustNextMQ(t, q, target); got.ID != old.ID {
		t.Fatal("lost old queue")
	}
}
