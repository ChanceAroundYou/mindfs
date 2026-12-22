package api

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

type interruptAfterReceipt struct{ app *AppContext }

func (s interruptAfterReceipt) SendWorkflowComment(ctx context.Context, exec kanban.WorkflowNodeExecution, body string) error {
	if err := s.app.SendWorkflowComment(ctx, exec, body); err != nil {
		return err
	}
	return context.Canceled // process stops before the queue acknowledges the receipt
}

func TestWorkflowQueueRecoveryAfterReceipt(t *testing.T) {
	ctx := t.Context()
	app, rootID := newWorkflowAdapterTestApp(t)
	root, ok := app.Dirs.Get(rootID)
	if !ok {
		t.Fatal("missing root")
	}
	store, err := kanban.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "queue"})
	if err != nil {
		t.Fatal(err)
	}
	node := kanban.WorkflowNode{ID: "n", Kind: kanban.NodeKindAgent, Params: map[string]any{"agent": "claude", "model": "sonnet"}}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "t", TaskNumber: 1, Name: "queue"}, node, kanban.RunflowNode{ID: "nr", RunID: "r", NodeID: "n", SessionKey: created.Key})
	msg := kanban.QueuedMessage{TaskID: "t", RootID: rootID, RunflowID: "r", NodeID: "n", TargetKind: kanban.MessageTargetNode, TargetSessionKey: created.Key, BindingVersion: 1, Body: "queue test", IdempotencyKey: "cmd"}
	q := store.MessageQueue()
	first, _, err := q.Enqueue(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	if sent, err := q.DeliverNextNode(ctx, exec, 1, interruptAfterReceipt{app}); sent || !errors.Is(err, context.Canceled) {
		t.Fatalf("interruption: %v %v", sent, err)
	}
	if got := countSessionUserRows(t, manager, created.Key); got != 1 {
		t.Fatalf("before restart: %d rows", got)
	}
	if err := manager.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	app = &AppContext{Dirs: app.Dirs}
	manager, err = app.GetSessionManager(rootID)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	store, err = kanban.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q = store.MessageQueue()
	if rows, err := q.ListPending(ctx, "t"); err != nil || len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatalf("lost pending delivery: %v %v", rows, err)
	}
	if sent, err := q.DeliverNextNode(ctx, exec, 1, app); !sent || err != nil {
		t.Fatalf("recovery: %v %v", sent, err)
	}
	if rows, err := q.ListPending(ctx, "t"); err != nil || len(rows) != 0 {
		t.Fatalf("not consumed: %v %v", rows, err)
	}
	msg.IdempotencyKey = "unknown"
	next, _, err := q.Enqueue(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ClaimDelivery(ctx, created.Key, next.ID); err != nil {
		t.Fatal(err)
	}
	if sent, err := q.DeliverNextNode(ctx, exec, 1, app); sent || !errors.Is(err, session.ErrDeliveryOutcomeUnknown) {
		t.Fatalf("unknown: %v %v", sent, err)
	}
	if rows, err := q.ListPending(ctx, "t"); err != nil || len(rows) != 1 || rows[0].ID != next.ID {
		t.Fatalf("lost unknown: %v %v", rows, err)
	}
	if got := countSessionUserRows(t, manager, created.Key); got != 1 {
		t.Fatalf("after restart: %d rows", got)
	}
}
