package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func countSessionUserRows(t *testing.T, manager *session.Manager, key string) int {
	t.Helper()
	current, err := manager.Get(context.Background(), key, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	rows := 0
	for _, exchange := range current.Exchanges {
		if exchange.Role == "user" {
			rows++
		}
	}
	return rows
}

// TestSendWorkflowCommentDeliveryReplayAndUnknown covers the full adapter:
// exec.DeliveryID reaches SendMessageInput, an accepted replay does not add a
// turn, and an ambiguous receiver claim returns an explicit verification error.
func TestSendWorkflowCommentDeliveryReplayAndUnknown(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "CommentDelivery"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	node := kanban.WorkflowNode{ID: "slow", Name: "长任务", Kind: kanban.NodeKindAgent, Params: map[string]any{
		"agent": "claude",
		"model": "sonnet",
	}}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-comment-delivery", TaskNumber: 21, Name: "留言投递"}, node,
		kanban.NodeRun{ID: "nr-delivery", RunID: "run-delivery", NodeID: "slow", Attempt: 1, SessionKey: created.Key})
	exec.DeliveryID = "delivery-comment-1"

	if err := app.SendWorkflowComment(ctx, exec, "第一条留言"); err != nil {
		t.Fatalf("first SendWorkflowComment: %v", err)
	}
	if err := app.SendWorkflowComment(ctx, exec, "改了正文也算同一条投递"); err != nil {
		t.Fatalf("replay SendWorkflowComment: %v", err)
	}
	if got := countSessionUserRows(t, manager, created.Key); got != 1 {
		t.Fatalf("user rows after replay = %d, want 1", got)
	}

	other := exec
	other.DeliveryID = "delivery-comment-2"
	if err := app.SendWorkflowComment(ctx, other, "第一条留言"); err != nil {
		t.Fatalf("different delivery SendWorkflowComment: %v", err)
	}
	if got := countSessionUserRows(t, manager, created.Key); got != 2 {
		t.Fatalf("user rows after distinct delivery = %d, want 2", got)
	}

	unknown := exec
	unknown.DeliveryID = "delivery-comment-crashed"
	if disposition, err := manager.ClaimDelivery(ctx, created.Key, unknown.DeliveryID); err != nil || disposition != session.DeliveryClaimed {
		t.Fatalf("seed crashed claim = (%q, %v)", disposition, err)
	}
	err = app.SendWorkflowComment(ctx, unknown, "中断后的重试")
	if !errors.Is(err, session.ErrDeliveryOutcomeUnknown) {
		t.Fatalf("unknown replay error = %v, want ErrDeliveryOutcomeUnknown", err)
	}
	if got := countSessionUserRows(t, manager, created.Key); got != 2 {
		t.Fatalf("user rows after unknown replay = %d, want 2", got)
	}
}

func TestSharedWorkflowSessionWaitIsCancellable(t *testing.T) {
	app := &AppContext{}
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	app.workflowTurnOverride = func(ctx context.Context, req workflowTurnRequest) (string, error) {
		if req.DeliveryID == "first" {
			close(entered)
			<-release
		}
		return req.DeliveryID, nil
	}
	req := workflowTurnRequest{RootID: "root", SessionKey: "shared", DeliveryID: "first"}
	go func(first workflowTurnRequest) {
		result, err := app.runWorkflowTurn(context.Background(), first)
		if result != "first" {
			err = errors.New("wrong result")
		}
		done <- err
	}(req)
	<-entered
	req.DeliveryID = "second"
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := app.runWorkflowTurn(ctx, req)
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("concurrent turn entered busy session: %v", err)
	}
	if got, e := app.runWorkflowTurn(context.Background(), req); e != nil || got != "second" {
		t.Fatalf("after release: %q %v", got, e)
	}
}

// 模拟接收已持久化、发送端尚未确认时进程退出。
type lostCommentAck struct{ app *AppContext }

func (s lostCommentAck) SendWorkflowComment(ctx context.Context, exec kanban.WorkflowNodeExecution, body string) error {
	if err := s.app.SendWorkflowComment(ctx, exec, body); err != nil {
		return err
	}
	return context.DeadlineExceeded
}
func TestNodeDeliveryReopenAfterLostAck(t *testing.T) {
	t.Setenv("MINDFS_TASK_DB_DIR", t.TempDir())
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	root, ok := app.Dirs.Get(rootID)
	if !ok {
		t.Fatal("missing isolated root")
	}
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "LostAck"})
	if err != nil {
		t.Fatal(err)
	}
	node := kanban.WorkflowNode{ID: "worker", Kind: kanban.NodeKindAgent, Params: map[string]any{"agent": "claude", "model": "sonnet"}}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-replay", TaskNumber: 22, Name: "重放"}, node, kanban.NodeRun{ID: "nr", RunID: "run", NodeID: node.ID, Attempt: 1, SessionKey: created.Key, BindingVersion: 3})
	store, err := kanban.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if store != nil {
			store.Close()
		}
	})
	msg, inserted, err := store.MessageQueue().Enqueue(ctx, kanban.QueuedMessage{RootID: rootID, TaskID: exec.Task.ID, RunflowID: "run", TargetKind: kanban.MessageTargetNode, NodeID: node.ID, TargetSessionKey: created.Key, BindingVersion: 3, Body: "仅一次", IdempotencyKey: "replay"})
	if err != nil || !inserted {
		t.Fatalf("enqueue %v %v", inserted, err)
	}
	if ack, err := store.MessageQueue().DeliverNextNode(ctx, exec, 3, lostCommentAck{app}); ack || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fault %v %v", ack, err)
	}
	if n := countSessionUserRows(t, manager, created.Key); n != 1 {
		t.Fatalf("before restart: %d", n)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = kanban.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.MessageQueue().ListPending(ctx, exec.Task.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != msg.ID {
		t.Fatalf("pending %v %v", rows, err)
	}
	if ack, err := store.MessageQueue().DeliverNextNode(ctx, exec, 3, app); !ack || err != nil {
		t.Fatalf("replay %v %v", ack, err)
	}
	if n := countSessionUserRows(t, manager, created.Key); n != 1 {
		t.Fatalf("after restart: %d", n)
	}
	if rows, err := store.MessageQueue().ListPending(ctx, exec.Task.ID); err != nil || len(rows) != 0 {
		t.Fatalf("unconfirmed %v %v", rows, err)
	}
}
