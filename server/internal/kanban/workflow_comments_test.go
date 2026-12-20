package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

type recordingCommentSender struct {
	calls []struct {
		sessionKey string
		message    string
	}
	execs  []WorkflowNodeExecution
	onSend func(WorkflowNodeExecution)
	err    error
}

func (r *recordingCommentSender) SendWorkflowComment(_ context.Context, exec WorkflowNodeExecution, message string) error {
	r.calls = append(r.calls, struct {
		sessionKey string
		message    string
	}{exec.RunflowNode.SessionKey, message})
	r.execs = append(r.execs, exec)
	if r.onSend != nil {
		r.onSend(exec)
	}
	return r.err
}

// newWorkflowCommentFixture builds one task + one engine-bound run and wires the
// service to the exact same TaskStore (no second connection to the same file).
func newWorkflowCommentFixture(t *testing.T, taskID, runID string, graph WorkflowDefinition) (*TaskStore, *Service, *Runflow, fs.RootInfo) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("wf-comment-root", "wf-comment-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if graph.Defaults == nil {
		graph.Defaults = &WorkflowDefaults{Model: "sonnet"}
	}
	run := &Runflow{ID: runID, TaskID: taskID, Revision: 1, Graph: graph}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	svc := NewService(testRoots{root: root})
	svc.SetWriterGate(NewWriterGate())
	svc.stores = map[string]*TaskStore{root.ID: store}
	return store, svc, run, root
}

// startWorkflowAgentNode puts one agent RunflowNode into the exact state a live turn
// has at submission time: claimed, running, session already persisted.
func startWorkflowAgentNode(t *testing.T, store *TaskStore, runID, nodeID, sessionKey string) RunflowNode {
	t.Helper()
	ctx := context.Background()
	nr := RunflowNode{ID: runflowNodeID(runID, nodeID, "", 0, 1), RunID: runID, NodeID: nodeID, Attempt: 1, Status: RunflowNodeQueued}
	claimed, won, err := store.ClaimRunflowNode(ctx, nr)
	if err != nil || !won {
		t.Fatalf("ClaimRunflowNode(%s) won=%v err=%v", nodeID, won, err)
	}
	started := time.Now().UTC()
	if err := store.BeginRunflowNode(ctx, claimed, started); err != nil {
		t.Fatalf("BeginRunflowNode(%s): %v", nodeID, err)
	}
	if err := store.BindWorkflowNodeSession(ctx, claimed, sessionKey); err != nil {
		t.Fatalf("BindWorkflowNodeSession(%s): %v", nodeID, err)
	}
	got, err := store.RunflowNodeByKey(ctx, runID, nodeID, "", 0, 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey(%s): %v", nodeID, err)
	}
	return got
}

func postTestComment(t *testing.T, store *TaskStore, taskID, commentID, body, expected string) ContinueRequest {
	t.Helper()
	_, req, err := store.PostComment(context.Background(), PostCommentInput{
		TaskID: taskID, CommentID: commentID, Author: "user", Role: RoleUser, Body: body,
		ExpectedRunflowNodeID: expected,
	})
	if err != nil {
		t.Fatalf("PostComment(%s): %v", commentID, err)
	}
	return req
}

var workflowCommentTestGraph = WorkflowDefinition{
	Nodes: []WorkflowNode{
		{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
		{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "审查登录页"}},
		{ID: "done", Kind: NodeKindNotify, Params: map[string]any{"message": "完成"}},
	},
	Edges: []WorkflowEdge{{From: "build", To: "review"}, {From: "review", To: "done"}},
}

// D3: exactly one active Agent RunflowNode receives the comment, bound to the
// exact node run id and session; that binding never moves afterwards.
func TestWorkflowCommentBindsExactActiveRunflowNodeAndIsImmutable(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-bind-task", "wf-bind-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")

	req := postTestComment(t, store, run.TaskID, "c1", "继续实现", "")
	if req.Status != ContinueRequestQueued || req.RunflowNodeID != build.ID || req.SessionKey != "sess-build" {
		t.Fatalf("binding = %#v, want queued to %s/sess-build", req, build.ID)
	}
	acts, err := store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(acts) != 1 || acts[0].RunID != run.ID || acts[0].RunflowNodeID != build.ID {
		t.Fatalf("comment activity correlation = %#v, want run/node", acts)
	}

	// A second branch becomes active; the frozen binding must not move to it.
	review := startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	if _, err := store.BindCommentToActiveRunflowNode(ctx, run.TaskID, "c1", review.ID); !errors.Is(err, ErrCommentBindingConflict) {
		t.Fatalf("explicit rebind err = %v, want ErrCommentBindingConflict", err)
	}
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: run.TaskID, CommentID: "c1", Author: "user", Role: RoleUser, Body: "继续实现",
		ExpectedRunflowNodeID: review.ID,
	}); !errors.Is(err, ErrCommentBindingConflict) {
		t.Fatalf("retry with different target err = %v, want ErrCommentBindingConflict", err)
	}
	again, err := store.BindCommentToActiveRunflowNode(ctx, run.TaskID, "c1", "")
	if err != nil || again.RunflowNodeID != build.ID || again.SessionKey != "sess-build" {
		t.Fatalf("immutable binding = %#v err=%v, want %s/sess-build", again, err, build.ID)
	}

	// An explicit target that is not active is rejected before anything persists.
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: run.TaskID, CommentID: "c2", Author: "user", Role: RoleUser, Body: "改到不存在节点",
		ExpectedRunflowNodeID: "missing-node-run",
	}); !errors.Is(err, ErrCommentTargetNotActive) {
		t.Fatalf("invalid target err = %v, want ErrCommentTargetNotActive", err)
	}
	if _, err := store.ListContinueRequests(ctx, run.TaskID); err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
}

// D3 default: several active branches queue the comment; it binds only after
// convergence to exactly one active node, and is never fanned out.
func TestWorkflowCommentQueuesUntilUniqueActiveNodeConverges(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-converge-task", "wf-converge-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	review := startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")

	req := postTestComment(t, store, run.TaskID, "c1", "两个分支都在跑", "")
	if req.Status != ContinueRequestQueued || req.RunflowNodeID != "" || req.SessionKey != "" {
		t.Fatalf("multi-active binding = %#v, want queued without target", req)
	}

	// build ends; review is the only active agent branch left.
	finishedAt := time.Now().UTC()
	if err := store.FinishRunflowNode(ctx, build, RunflowNodeSuccess, map[string]any{"summary": "ok"}, finishedAt, WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatalf("FinishRunflowNode(build): %v", err)
	}
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, build, RunflowNodeSuccess); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got, err := store.BindCommentToActiveRunflowNode(ctx, run.TaskID, "c1", "")
	if err != nil {
		t.Fatalf("BindCommentToActiveRunflowNode: %v", err)
	}
	if got.RunflowNodeID != review.ID || got.SessionKey != "sess-review" || got.Status != ContinueRequestQueued {
		t.Fatalf("converged binding = %#v, want queued to %s/sess-review", got, review.ID)
	}
}

// D3: zero active agent nodes means a new execution phase. The comment must not
// be auto-bound to a node that starts later, and a terminal run must not revive.
func TestWorkflowCommentZeroActiveAndTerminalRunDoNotBind(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-phase-task", "wf-phase-run", workflowCommentTestGraph)

	req := postTestComment(t, store, run.TaskID, "c1", "开启新阶段", "")
	if req.Status != ContinueRequestPendingPhase || req.RunflowNodeID != "" {
		t.Fatalf("zero-active binding = %#v, want pending_phase without target", req)
	}

	// A branch starting (and finishing) later must not pick up the phase comment.
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	if err := store.FinishRunflowNode(ctx, build, RunflowNodeSuccess, map[string]any{"summary": "ok"}, time.Now().UTC(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, build, RunflowNodeSuccess); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(sender.calls) != 0 {
		t.Fatalf("pending_phase comment was delivered: %#v", sender.calls)
	}
	got, err := store.BindCommentToActiveRunflowNode(ctx, run.TaskID, "c1", "")
	if err != nil {
		t.Fatalf("BindCommentToActiveRunflowNode: %v", err)
	}
	if got.Status != ContinueRequestPendingPhase || got.RunflowNodeID != "" {
		t.Fatalf("phase comment changed = %#v, want still pending_phase", got)
	}

	// Terminal task: new comments stay blocked and never resurrect the run.
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusSuccess, true); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	term := postTestComment(t, store, run.TaskID, "c2", "完成之后再说", "")
	if term.Status != ContinueRequestBlocked || term.RunflowNodeID != "" {
		t.Fatalf("terminal binding = %#v, want blocked without target", term)
	}
	blocked, err := store.BindCommentToActiveRunflowNode(ctx, run.TaskID, "c2", "")
	if err != nil || blocked.Status != ContinueRequestBlocked || blocked.RunflowNodeID != "" {
		t.Fatalf("terminal run resurrected: %#v err=%v", blocked, err)
	}
}

// D3 delivery: once the bound RunflowNode is terminal, queued comments drain FIFO
// into that exact session. The task is still non-terminal here (next node has
// not started), which is when a continuation turn is allowed.
func TestWorkflowCommentsDrainFIFOToSameSessionAfterRunflowNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-fifo-task", "wf-fifo-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	for _, id := range []string{"c1", "c2", "c3"} {
		req := postTestComment(t, store, run.TaskID, id, "msg-"+id, "")
		if req.RunflowNodeID != build.ID {
			t.Fatalf("comment %s bound to %q, want %s", id, req.RunflowNodeID, build.ID)
		}
	}

	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, run.Graph.Nodes[0], build, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	if len(sender.calls) != 3 {
		t.Fatalf("delivered %d comments, want 3: %#v", len(sender.calls), sender.calls)
	}
	for i, want := range []string{"msg-c1", "msg-c2", "msg-c3"} {
		if sender.calls[i].message != want || sender.calls[i].sessionKey != "sess-build" {
			t.Fatalf("delivery[%d] = %#v, want %q to sess-build", i, sender.calls[i], want)
		}
	}
	requests, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	for _, r := range requests {
		if r.Status != ContinueRequestConsumed || r.RunflowNodeID != build.ID || r.SessionKey != "sess-build" {
			t.Fatalf("request %s = %#v, want consumed on the bound node", r.CommentID, r)
		}
	}
	// The outbox projection must be a faithful copy, not an empty message row.
	outbox := &OutboxService{Store: store}
	projected, err := outbox.GetRequest(ctx, "c2")
	if err != nil {
		t.Fatalf("outbox GetRequest: %v", err)
	}
	if projected.Message != "msg-c2" || projected.RunflowNodeID != build.ID || projected.SessionKey != "sess-build" {
		t.Fatalf("outbox projection = %#v, want msg-c2 on %s/sess-build", projected, build.ID)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want pending (review not started)", task.Status)
	}
}

// D3 delivery on the node that itself completes the task: a comment posted
// during a single-agent run must still drain FIFO into that session before the
// task projects to success. Projecting first would make reconcile see a terminal
// task and block a message that belongs to the RunflowNode that just finished.
func TestWorkflowCommentDeliveredWhenFinishingNodeCompletesTask(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
	}}
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-final-comment-task", "wf-final-comment-run", graph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	postTestComment(t, store, run.TaskID, "c1", "顺便改一下文案", "")

	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, graph.Nodes[0], build, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	if len(sender.calls) != 1 || sender.calls[0].message != "顺便改一下文案" || sender.calls[0].sessionKey != "sess-build" {
		t.Fatalf("delivery = %#v, want the comment on sess-build before the task turns terminal", sender.calls)
	}
	// 跑完停在待审核（不是终态）：留言投递仍必须先于任务状态投影完成。
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil || task.Status != StatusWaitingUser {
		t.Fatalf("task after final node = %#v err=%v, want waiting_user (review)", task, err)
	}
	requests, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil || len(requests) != 1 || requests[0].Status != ContinueRequestConsumed {
		t.Fatalf("continue requests = %#v err=%v, want consumed", requests, err)
	}
}

// A concurrent graph edit legitimately bumps the run revision between the
// RunflowNode terminal write and the projection write. The projection must reload,
// reapply only its own node keys, and preserve the other writer's fields.

// 投递前失败（工作目录不可用）没有产生任何副作用，不能记成 delivery_failed：
// 那条留言一条都没发出去，标 needs_user 才能让重试节点把它们带走。
func TestWorkflowCommentWorkspaceFailureKeepsCommentsRetryable(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-ws-fail-task", "wf-ws-fail-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	for _, id := range []string{"c1", "c2"} {
		postTestComment(t, store, run.TaskID, id, "msg-"+id, "")
	}
	// 节点树、任务树都为空且 Roots 不可用：workflowCommentDeliveryWorkspace 必然失败。
	svc.Roots = nil
	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)

	node, _ := workflowNodeByID(run.Graph, "build")
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, node, build, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	if len(sender.calls) != 0 {
		t.Fatalf("sender called %d times, want none", len(sender.calls))
	}
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil || len(reqs) != 2 {
		t.Fatalf("requests = %#v err=%v", reqs, err)
	}
	for _, r := range reqs {
		if r.Status != ContinueRequestNeedsUser {
			t.Fatalf("comment %s status = %q, want needs_user (nothing was sent, retry is safe)", r.CommentID, r.Status)
		}
	}
	acts, err := store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	var card *TaskActivity
	for i := range acts {
		if acts[i].Type == ActivityTypeAttention && acts[i].RunflowNodeID == build.ID {
			card = &acts[i]
		}
	}
	if card == nil || !strings.Contains(card.Body, "重试") {
		t.Fatalf("card = %#v, want a needs_you card pointing at retry", card)
	}
}

// 发送返回错误时结果未知：这一条可能已经送达，绝不自动重发；后面的留言
// 一条都没发过，必须保持可重试，而不是被 blocked 永久吞掉。
func TestWorkflowCommentSendFailureKeepsUntriedCommentsRetryable(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-send-fail-task", "wf-send-fail-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	for _, id := range []string{"c1", "c2", "c3"} {
		postTestComment(t, store, run.TaskID, id, "msg-"+id, "")
	}
	sender := &recordingCommentSender{err: errors.New("transport down")}
	svc.SetWorkflowCommentSender(sender)

	node, _ := workflowNodeByID(run.Graph, "build")
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, node, build, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	if len(sender.calls) != 1 {
		t.Fatalf("sender called %d times, want one attempt", len(sender.calls))
	}
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil || len(reqs) != 3 {
		t.Fatalf("requests = %#v err=%v", reqs, err)
	}
	got := map[string]string{}
	for _, r := range reqs {
		got[r.CommentID] = r.Status
	}
	if got["c1"] != ContinueRequestDeliveryFailed {
		t.Fatalf("c1 status = %q, want delivery_failed (send outcome unknown)", got["c1"])
	}
	for _, id := range []string{"c2", "c3"} {
		if got[id] != ContinueRequestNeedsUser {
			t.Fatalf("%s status = %q, want needs_user (never attempted, retry is safe)", id, got[id])
		}
	}
}

// 现场形态（#134/#135 那一类）：Router 点名把话回给这个节点**更早**那次尝试的
// 会话。绑定层如实记下那个 session_key（DeliverActivityToRunflowNodeSession 的
// requestedSessionKey 分支），回执也报它；但 FIFO 投递一直用节点行**当前**绑的
// 会话。行与点名不同时，留言落在行上那只会话、回执说的却是另一只 ——
// 「执行器使用的 session 必须等于回执所报告的 session」就是被这条破的。
func TestWorkflowCommentDeliversToTheSessionTheReceiptReports(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-comment-session-task", "wf-comment-session-run", agentGraph("build"))
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	earlierID := runflowNodeID(run.ID, "build", "", 0, 1)
	if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: earlierID, RunID: run.ID, NodeID: "build", Attempt: 1,
		Status: RunflowNodeFail, SessionKey: "sess-earlier",
	}); err != nil || !ok {
		t.Fatalf("claim earlier attempt: ok=%v err=%v", ok, err)
	}
	currentID := runflowNodeID(run.ID, "build", "", 0, 2)
	if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: currentID, RunID: run.ID, NodeID: "build", Attempt: 2,
		Status: RunflowNodeRunning, SessionKey: "sess-current",
	}); err != nil || !ok {
		t.Fatalf("claim current attempt: ok=%v err=%v", ok, err)
	}
	act, err := store.AppendTaskActivity(ctx, TaskActivity{
		ID: "act-comment-session", TaskID: run.TaskID, Type: ActivityTypeSystemEvent,
		Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "回到早先那只会话继续",
	})
	if err != nil {
		t.Fatalf("AppendTaskActivity: %v", err)
	}
	req, err := store.DeliverActivityToRunflowNodeSession(ctx, run.TaskID, act.ID, currentID, "sess-earlier")
	if err != nil {
		t.Fatalf("DeliverActivityToRunflowNodeSession: %v", err)
	}
	if req.SessionKey != "sess-earlier" {
		t.Fatalf("bound session = %q, want the named sess-earlier", req.SessionKey)
	}

	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, run.Graph.Nodes[0], RunflowNode{
		ID: currentID, RunID: run.ID, NodeID: "build", Attempt: 2,
		Status: RunflowNodeRunning, SessionKey: "sess-current",
	}, RunflowNodeSuccess, WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	if len(sender.calls) != 1 {
		t.Fatalf("delivered %d comments, want 1: %#v", len(sender.calls), sender.calls)
	}
	if sender.calls[0].sessionKey != "sess-earlier" {
		t.Fatalf("delivered to %q, want the session the receipt reports (sess-earlier)", sender.calls[0].sessionKey)
	}
}
