package kanban

// 两个新动词的针对性测试：interrupt_node（只打断回合，节点留着）与
// send_to_node（把 Router 自己的话送进在跑节点的会话）。
//
// 钉住的核心事实：
//   - 打断不改行状态、不杀进程；非 running 的行拒绝（否则 Router 以为打断了什么）。
//   - send_to_node 的目标由调用方点名，不经过活动集合推导；非 running 或没会话
//     的行拒绝 —— 那两种情况 outbox 里的话没人消费，承诺送达会是假话。

import (
	"context"
	"errors"
	"testing"
)

type interruptCanceller struct{ calls []string }

func (c *interruptCanceller) CancelWorkflowNode(ctx context.Context, runflowNode RunflowNode) error {
	c.calls = append(c.calls, runflowNode.ID)
	return nil
}

func interruptHarness(t *testing.T, runID string, status, sessionKey string) (*Service, *TaskStore, Task, *interruptCanceller) {
	t.Helper()
	svc, root, store, task, run := nodeStatusHarness(t, runID)
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: status, SessionKey: sessionKey,
	})
	if _, err := store.db.ExecContext(context.Background(),
		`UPDATE runflow_nodes SET session_key = ? WHERE id = ?`, sessionKey, nr.ID); err != nil {
		t.Fatalf("seed session_key: %v", err)
	}
	nr.Status = status
	nr.SessionKey = sessionKey
	c := &interruptCanceller{}
	svc.WorkflowNodeCancellerPort = c
	return svc, store, task, c
}

func TestInterruptNodeLeavesNodeRunningAndAsksTheAdapter(t *testing.T) {
	svc, store, task, c := interruptHarness(t, "run-interrupt-live", RunflowNodeRunning, "sess-int-1")
	run := taskLatestRun(t, store, task.ID)
	nrID := runflowNodeID(run.ID, "node-1", "", 0)

	if err := svc.InterruptWorkflowNodeForRouter(context.Background(), task.RootID, task.ID, nrID, "这一回合方向不对"); err != nil {
		t.Fatalf("InterruptWorkflowNodeForRouter: %v", err)
	}
	if len(c.calls) != 1 || c.calls[0] != nrID {
		t.Fatalf("canceller calls = %v, want [%s]", c.calls, nrID)
	}
	// 打断的判据就是「行没动」：状态仍是 running。改成 cancelled 就退化成取消。
	if got := nodeStatusNow(t, store, nrID); got != RunflowNodeRunning {
		t.Fatalf("status after interrupt = %s, want running", got)
	}
	var events int
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM task_events WHERE task_id = ? AND type = 'node_interrupted_by_router'`, task.ID).Scan(&events); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if events != 1 {
		t.Fatalf("node_interrupted_by_router events = %d, want 1", events)
	}
}

func TestInterruptNodeRejectsRowsWithoutALiveTurn(t *testing.T) {
	cases := []struct{ name, status, session string }{
		{"queued", RunflowNodePending, ""},
		{"waiting_user", RunflowNodePending, "sess-w"},
		{"running without session", RunflowNodeRunning, ""},
		{"unknown", RunflowNodePending, "sess-u"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, task, _ := interruptHarness(t, "run-interrupt-reject-"+tc.name, tc.status, tc.session)
			run := taskLatestRun(t, store, task.ID)
			err := svc.InterruptWorkflowNodeForRouter(context.Background(), task.RootID, task.ID,
				runflowNodeID(run.ID, "node-1", "", 0), "x")
			if !errors.Is(err, ErrRunflowNodeNotActionable) {
				t.Fatalf("err = %v, want ErrRunflowNodeNotActionable", err)
			}
		})
	}
}

// taskLatestRun 取任务当前 Run（测试里每个 harness 只有一个 Run）。
func taskLatestRun(t *testing.T, store *TaskStore, taskID string) *Runflow {
	t.Helper()
	run, err := store.RunflowForTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("RunflowForTask(%s): %v", taskID, err)
	}
	return run
}

func TestSendToNodeBindsToTheNamedRunningNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-send", "run-send", agentGraph("node-1"))
	if err := store.UpdateTaskStatus(ctx, "task-send", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodeRunning, SessionKey: "sess-send-1",
	}); err != nil || !ok {
		t.Fatalf("claim node run: ok=%v err=%v", ok, err)
	}
	act, err := store.AppendTaskActivity(ctx, TaskActivity{
		ID: "act-send-1", TaskID: "task-send", Type: ActivityTypeSystemEvent,
		Author: "router", Role: "system", Status: ActivityStatusCompleted,
		Body: "先把测试跑完再提交",
	})
	if err != nil {
		t.Fatalf("AppendTaskActivity: %v", err)
	}

	nrID := runflowNodeID(run.ID, "node-1", "", 0)
	req, err := store.DeliverActivityToRunflowNode(ctx, "task-send", act.ID, nrID)
	if err != nil {
		t.Fatalf("DeliverActivityToRunflowNode: %v", err)
	}
	if req.RunflowNodeID != nrID || req.SessionKey != "sess-send-1" {
		t.Fatalf("request bound to %+v, want node %s / session sess-send-1", req, nrID)
	}
	// 留言正文必须进了队列 —— 否则「已送达」是假话。作者留在 task_activities，
	// 队列只带正文。
	queued, err := getCommentForTest(ctx, store, act.ID)
	if err != nil {
		t.Fatalf("read queued comment: %v", err)
	}
	body := queued.Message
	if body != "先把测试跑完再提交" {
		t.Fatalf("queued body = %q", body)
	}
	msgs, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil || len(msgs) != 1 || msgs[0].TargetSessionKey != req.SessionKey || msgs[0].RunflowID != run.ID || msgs[0].Body != body {
		t.Fatalf("pending=%+v err=%v", msgs, err)
	}
	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	nr, err := store.RunflowNodeByKey(ctx, run.ID, "node-1", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, nr, RunflowNodeSuccess); err != nil {
		t.Fatal(err)
	}
	if len(sender.execs) != 1 || sender.execs[0].DeliveryID != msgs[0].ID {
		t.Fatalf("missing stable delivery: %d", len(sender.execs))
	}
	if left, err := store.MessageQueue().ListPending(ctx, run.TaskID); err != nil || len(left) != 0 {
		t.Fatalf("remaining=%v err=%v", left, err)
	}

}

func TestSendToNodeBindsSelectedSessionAndRejectsUnbound(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-send-hist", "run-send-hist", agentGraph("node-1"))
	if err := store.UpdateTaskStatus(ctx, "task-send-hist", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	currentID := runflowNodeID(run.ID, "node-1", "", 0)
	if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: currentID, RunID: run.ID, NodeID: "node-1",
		Status: RunflowNodeRunning, SessionKey: "sess-current",
	}); err != nil || !ok {
		t.Fatalf("claim node run: ok=%v err=%v", ok, err)
	}
	act, err := store.AppendTaskActivity(ctx, TaskActivity{
		ID: "act-send-hist", TaskID: "task-send-hist", Type: ActivityTypeSystemEvent,
		Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "在当前会话继续",
	})
	if err != nil {
		t.Fatalf("AppendTaskActivity: %v", err)
	}
	req, err := store.DeliverActivityToRunflowNodeSession(ctx, "task-send-hist", act.ID, currentID, "sess-current")
	if err != nil {
		t.Fatalf("DeliverActivityToRunflowNodeSession: %v", err)
	}
	if req.RunflowNodeID != currentID || req.SessionKey != "sess-current" {
		t.Fatalf("request bound to %+v, want current node and its bound session", req)
	}
	// 唯一 Node 模型：不在节点行上的会话直接拒绝，绝不凭字符串信任落库。
	act2, err := store.AppendTaskActivity(ctx, TaskActivity{
		ID: "act-send-unbound", TaskID: "task-send-hist", Type: ActivityTypeSystemEvent,
		Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "换个会话试试",
	})
	if err != nil {
		t.Fatalf("AppendTaskActivity(unbound): %v", err)
	}
	if _, err := store.DeliverActivityToRunflowNodeSession(ctx, "task-send-hist", act2.ID, currentID, "sess-never-bound"); !errors.Is(err, ErrCommentTargetNotActive) {
		t.Fatalf("err = %v, want ErrCommentTargetNotActive", err)
	}
}

func TestSendToNodeRejectsRowsNobodyWouldConsume(t *testing.T) {
	cases := []struct {
		name, status, reason, session string
	}{
		{"success", RunflowNodeSuccess, "", "sess-send-ok"},
		{"fail", RunflowNodeFail, "", "sess-send-f"},
		// recovery-pending 承接旧 unknown：先 resume_node 重排，不直接投递。
		{"recovery_pending", RunflowNodePending, RunflowNodePendingReasonRecoveryRequired, "sess-send-u"},
		{"cancelled", RunflowNodeCancelled, "", "sess-send-c"},
		// 等答复的行承接旧 waiting_user：先 answer_ask，不直接投递。
		{"awaiting_answer", RunflowNodePending, RunflowNodePendingReasonAwaitingAnswer, "sess-send-w"},
		{"running without session", RunflowNodeRunning, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, _, run, _ := newWorkflowCommentFixture(t, "task-send-"+tc.name, "run-send-"+tc.name, agentGraph("node-1"))
			if err := store.UpdateTaskStatus(ctx, "task-send-"+tc.name, StatusRunning, false); err != nil {
				t.Fatalf("UpdateTaskStatus: %v", err)
			}
			id := runflowNodeID(run.ID, "node-1", "", 0)
			if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
				ID: id, RunID: run.ID, NodeID: "node-1",
				Status: tc.status, PendingReason: tc.reason, SessionKey: tc.session,
			}); err != nil || !ok {
				t.Fatalf("claim node run: ok=%v err=%v", ok, err)
			}
			if _, err := store.db.ExecContext(ctx,
				`UPDATE runflow_nodes SET session_key = ? WHERE id = ?`, tc.session, id); err != nil {
				t.Fatalf("seed session_key: %v", err)
			}
			act, err := store.AppendTaskActivity(ctx, TaskActivity{
				ID: "act-" + tc.name, TaskID: "task-send-" + tc.name, Type: ActivityTypeSystemEvent,
				Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "话",
			})
			if err != nil {
				t.Fatalf("AppendTaskActivity: %v", err)
			}
			if _, err := store.DeliverActivityToRunflowNode(ctx, act.TaskID, act.ID, id); !errors.Is(err, ErrCommentTargetNotActive) {
				t.Fatalf("err = %v, want ErrCommentTargetNotActive", err)
			}
		})
	}
}

func TestNodeQueueReopensAndRetries(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-send", "run-send", agentGraph("node-1"))
	if err := store.UpdateTaskStatus(ctx, "task-send", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodeRunning, SessionKey: "sess-send-1",
	}); err != nil || !ok {
		t.Fatalf("claim node run: ok=%v err=%v", ok, err)
	}
	act, err := store.AppendTaskActivity(ctx, TaskActivity{
		ID: "act-send-1", TaskID: "task-send", Type: ActivityTypeSystemEvent,
		Author: "router", Role: "system", Status: ActivityStatusCompleted,
		Body: "先把测试跑完再提交",
	})
	if err != nil {
		t.Fatalf("AppendTaskActivity: %v", err)
	}

	nrID := runflowNodeID(run.ID, "node-1", "", 0)
	req, err := store.DeliverActivityToRunflowNode(ctx, "task-send", act.ID, nrID)
	if err != nil {
		t.Fatalf("DeliverActivityToRunflowNode: %v", err)
	}
	if req.RunflowNodeID != nrID || req.SessionKey != "sess-send-1" {
		t.Fatalf("request bound to %+v, want node %s / session sess-send-1", req, nrID)
	}
	// 留言正文必须进了队列 —— 否则「已送达」是假话。作者留在 task_activities，
	// 队列只带正文。
	queued, err := getCommentForTest(ctx, store, act.ID)
	if err != nil {
		t.Fatalf("read queued comment: %v", err)
	}
	body := queued.Message
	if body != "先把测试跑完再提交" {
		t.Fatalf("queued body = %q", body)
	}
	msgs, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil || len(msgs) != 1 || msgs[0].TargetSessionKey != req.SessionKey || msgs[0].RunflowID != run.ID || msgs[0].Body != body {
		t.Fatalf("pending=%+v err=%v", msgs, err)
	}
	nr, err := store.RunflowNodeByID(ctx, nrID)
	if err != nil {
		t.Fatal(err)
	}
	nr.Status = RunflowNodeSuccess
	if err := store.UpsertRunflowNode(ctx, nr); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc.stores[root.ID] = reopened
	rs := &RouterService{service: svc, store: NewRouterStore(reopened.db), rootID: root.ID}
	sender := &recordingCommentSender{err: context.DeadlineExceeded}
	svc.SetWorkflowCommentSender(sender)
	_ = rs.recoverQueuedMessages(ctx)
	if len(sender.execs) != 1 {
		t.Fatalf("restart sends=%d", len(sender.execs))
	}
	sender.err = nil
	for i := 0; i < 2; i++ {
		if err := rs.recoverQueuedMessages(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(sender.execs) != 2 || sender.execs[0].DeliveryID != msgs[0].ID || sender.execs[1].DeliveryID != msgs[0].ID {
		t.Fatalf("retry sends=%d", len(sender.execs))
	}
}

func TestNodeQueueRecoveryIsolatesSiblingTargets(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-two", "run-two", agentGraph("a", "b"))
	must(t, store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false), "running")
	for _, id := range []string{"a", "b"} {
		nr := RunflowNode{ID: runflowNodeID(run.ID, id, "", 0), RunID: run.ID, NodeID: id, Status: RunflowNodeRunning, SessionKey: "session-" + id}
		if _, ok, err := store.ClaimRunflowNode(ctx, nr); err != nil || !ok {
			t.Fatalf("claim %s: %v", id, err)
		}
		act, err := store.AppendTaskActivity(ctx, TaskActivity{ID: "act-" + id, TaskID: run.TaskID, Type: ActivityTypeSystemEvent, Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: id})
		must(t, err, "append")
		_, err = store.DeliverActivityToRunflowNode(ctx, run.TaskID, act.ID, nr.ID)
		must(t, err, "enqueue")
		nr.Status = RunflowNodeSuccess
		must(t, store.UpsertRunflowNode(ctx, nr), "finish")
	}
	rs := &RouterService{service: svc, store: NewRouterStore(store.db), rootID: root.ID}
	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	must(t, rs.recoverQueuedMessages(ctx), "recover")
	seen := map[string]bool{}
	for _, exec := range sender.execs {
		if exec.RunflowNode.SessionKey != "session-"+exec.Prompt || exec.DeliveryID == "" {
			t.Fatalf("wrong target for %s", exec.Prompt)
		}
		seen[exec.Prompt] = true
	}
	if len(sender.execs) != 2 || !seen["a"] || !seen["b"] {
		t.Fatalf("deliveries=%v", seen)
	}
}

func TestNodeQueueRecoveryUsesEnqueueOrder(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-two", "run-two", agentGraph("a"))
	must(t, store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false), "running")
	for _, id := range []string{"a"} {
		nr := RunflowNode{ID: runflowNodeID(run.ID, id, "", 0), RunID: run.ID, NodeID: id, Status: RunflowNodeRunning, SessionKey: "session-" + id}
		if _, ok, err := store.ClaimRunflowNode(ctx, nr); err != nil || !ok {
			t.Fatalf("claim %s: %v", id, err)
		}
		for _, body := range []string{"z-first", "a-second"} {
			act, err := store.AppendTaskActivity(ctx, TaskActivity{ID: "act-" + body, TaskID: run.TaskID, Type: ActivityTypeSystemEvent, Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: body})
			must(t, err, "append")
			_, err = store.DeliverActivityToRunflowNode(ctx, run.TaskID, act.ID, nr.ID)
			must(t, err, "enqueue")
		}
		nr.Status = RunflowNodeSuccess
		must(t, store.UpsertRunflowNode(ctx, nr), "finish")
	}
	_, err := store.db.ExecContext(ctx, `UPDATE message_queue SET created_at=(SELECT MIN(created_at) FROM message_queue) WHERE task_id=?`, run.TaskID)
	must(t, err, "same timestamp")
	rs := &RouterService{service: svc, store: NewRouterStore(store.db), rootID: root.ID}
	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	must(t, rs.recoverQueuedMessages(ctx), "recover")
	if len(sender.execs) != 2 || sender.execs[0].Prompt != "z-first" || sender.execs[1].Prompt != "a-second" {
		t.Fatalf("wrong FIFO: %d deliveries", len(sender.execs))
	}
}

func TestNodeQueueRebindOnlyOriginalSession(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-switch", "run-switch", agentGraph("worker"))
	nr := startWorkflowAgentNode(t, store, run.ID, "worker", "old")
	act, err := store.AppendTaskActivity(ctx, TaskActivity{ID: "bound", TaskID: run.TaskID, Type: ActivityTypeSystemEvent, Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeliverActivityToRunflowNode(ctx, run.TaskID, act.ID, nr.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, act.ID, ContinueRequestNeedsUser, nr.ID, "old"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key  string
		want int64
	}{{"new", 0}, {"old", 1}} {
		n, err := store.RebindNeedsUserComments(ctx, run.TaskID, run.ID, nr.NodeID, nr.ID, tc.key)
		if err != nil || n != tc.want {
			t.Fatalf("session %s rebound %d want %d err=%v", tc.key, n, tc.want, err)
		}
	}
}

func TestNodeQueueRebindRejectsOldGeneration(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-aba", "run-aba", agentGraph("worker"))
	nr := startWorkflowAgentNode(t, store, run.ID, "worker", "old")
	act, err := store.AppendTaskActivity(ctx, TaskActivity{ID: "aba", TaskID: run.TaskID, Type: ActivityTypeSystemEvent, Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeliverActivityToRunflowNode(ctx, run.TaskID, act.ID, nr.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, act.ID, ContinueRequestNeedsUser, nr.ID, "old"); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "timeout"); err != nil || !ok {
		t.Fatalf("unknown %v %v", ok, err)
	}
	for _, key := range []string{"new", "old"} {
		if err := store.RebindWorkflowNodeSession(ctx, latestAttemptRow(t, store, run.ID, "worker"), key); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.RebindNeedsUserComments(ctx, run.TaskID, run.ID, nr.NodeID, nr.ID, "old"); err != nil || n != 0 {
		t.Fatalf("old generation rebound %d %v", n, err)
	}
}
