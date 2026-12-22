package kanban

import (
	"context"
	"sync"
	"testing"
)

func TestMessageQueueConfirmConsumedCAS(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)
	msg := mqNodeMessage("task-1", "node-1", "deliver me")
	msg.TargetSessionKey = "session-1"
	msg.BindingVersion = 1
	stored := mustEnqueueMQ(t, q, msg)

	good := MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-1", BindingVersion: 1,
	}
	badTargets := []struct {
		name   string
		id     string
		target MessageTarget
	}{
		{"unknown id", "qmsg_missing", good},
		{"wrong task", stored.ID, MessageTarget{RunflowID: "rf-1", TaskID: "task-2", Kind: good.Kind, NodeID: good.NodeID, SessionKey: good.SessionKey, BindingVersion: good.BindingVersion}},
		{"wrong kind", stored.ID, MessageTarget{TaskID: good.TaskID, Kind: MessageTargetRouter, NodeID: "", SessionKey: good.SessionKey, BindingVersion: good.BindingVersion}},
		{"wrong node", stored.ID, MessageTarget{RunflowID: "rf-1", TaskID: good.TaskID, Kind: good.Kind, NodeID: "node-2", SessionKey: good.SessionKey, BindingVersion: good.BindingVersion}},
		{"wrong session", stored.ID, MessageTarget{RunflowID: "rf-1", TaskID: good.TaskID, Kind: good.Kind, NodeID: good.NodeID, SessionKey: "session-2", BindingVersion: good.BindingVersion}},
		{"wrong binding version", stored.ID, MessageTarget{RunflowID: "rf-1", TaskID: good.TaskID, Kind: good.Kind, NodeID: good.NodeID, SessionKey: good.SessionKey, BindingVersion: 2}},
	}
	for _, tc := range badTargets {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := q.ConfirmConsumed(ctx, tc.id, tc.target)
			if err != nil {
				t.Fatalf("ConfirmConsumed: %v", err)
			}
			if ok {
				t.Fatal("ConfirmConsumed = true, want false")
			}
			pending, err := q.ListPending(ctx, "task-1")
			if err != nil {
				t.Fatalf("ListPending: %v", err)
			}
			if len(pending) != 1 || pending[0].ID != stored.ID {
				t.Fatalf("failed CAS removed or changed row: %+v", pending)
			}
		})
	}

	ok, err := q.ConfirmConsumed(ctx, stored.ID, good)
	if err != nil || !ok {
		t.Fatalf("valid ConfirmConsumed = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = q.ConfirmConsumed(ctx, stored.ID, good)
	if err != nil || ok {
		t.Fatalf("repeat ConfirmConsumed = (%v, %v), want (false, nil)", ok, err)
	}
	pending, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending after confirm: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("confirmed message still pending: %+v", pending)
	}
}

func TestMessageQueueConfirmConsumedEmptySessionMessage(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)
	msg := mqNodeMessage("task-1", "node-1", "unresolved target session")
	msg.TargetSessionKey = ""
	msg.BindingVersion = 3
	stored := mustEnqueueMQ(t, q, msg)

	target := MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-current", BindingVersion: 3,
	}
	ok, err := q.ConfirmConsumed(ctx, stored.ID, target)
	if err != nil || !ok {
		t.Fatalf("ConfirmConsumed empty-session message = (%v, %v), want (true, nil)", ok, err)
	}
}

func TestMessageQueueConfirmConsumedConcurrentCAS(t *testing.T) {
	ctx := context.Background()
	_, q := newMessageQueueTestStore(t)
	msg := mqNodeMessage("task-1", "node-1", "race")
	msg.BindingVersion = 1
	stored := mustEnqueueMQ(t, q, msg)
	target := MessageTarget{RunflowID: "rf-1",
		TaskID: "task-1", Kind: MessageTargetNode, NodeID: "node-1",
		SessionKey: "session-1", BindingVersion: 1,
	}

	const workers = 8
	results := make([]bool, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = q.ConfirmConsumed(ctx, stored.ID, target)
		}(i)
	}
	close(start)
	wg.Wait()

	wins := 0
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d error: %v", i, errs[i])
		}
		if results[i] {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent ConfirmConsumed winners = %d, want exactly 1", wins)
	}
	pending, err := q.ListPending(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending after concurrent confirm = %+v, want none", pending)
	}
}
