package kanban

// S12 会话连续性验收（计划 2026-12-19 §19 的 B07 / B11）：
//
//   - B07：workflow 节点成功后重开（ReopenWorkflowNode，默认 continue）沿用原会话，
//     重开的尝试在 driver 里仍然跑在原会话上。
//   - B11：两个节点共享同一会话时，各自的排队留言只由所属节点的收尾按 FIFO 投递，
//     归属不串、不重投；共享会话上的消息按节点收尾顺序串行到达。
//
// 注意：回合级「同一会话同一时刻只跑一回合」的串行化在 agent 会话层（kanban 之外）；
// 这里钉住的是 kanban 可观察的归属与 FIFO 投递语义。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// continuityFakeRunner 镜像生产 runner 的会话语义：续聊尝试沿用尝试已带的会话，
// 全新尝试才领新会话；并记录每次执行实际使用的会话键。
type continuityFakeRunner struct {
	mu       sync.Mutex
	executed []string
}

func (r *continuityFakeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	if key := strings.TrimSpace(exec.RunflowNode.SessionKey); key != "" {
		return key, nil
	}
	return "wf-session-fresh", nil
}

func (r *continuityFakeRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	r.executed = append(r.executed, exec.RunflowNode.SessionKey)
	r.mu.Unlock()
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}, nil
}

func (r *continuityFakeRunner) sessions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.executed...)
}

func TestWorkflowContinueKeepsOriginalSession(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{{
			ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现功能"},
		}},
	}
	store, svc, run, root := newWorkflowCommentFixture(t, "s12-reopen-task", "s12-reopen-run", graph)
	runner := &continuityFakeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "wf-session-orig")

	// 节点成功收尾（store 原语：只动行，不 finalize 整条 run）。
	if err := store.FinishRunflowNode(ctx, build, RunflowNodeSuccess,
		map[string]any{"summary": "ok"}, time.Now().UTC(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}

	// 成功后重开（默认 continue）：复活同一行，沿用原会话。
	retried, err := svc.ReopenWorkflowNode(ctx, root.ID, run.TaskID, build.ID, "", "")
	if err != nil {
		t.Fatalf("ReopenWorkflowNode: %v", err)
	}
	if retried.ID != build.ID {
		t.Fatalf("reopened row = %q, want the original row revived", retried.ID)
	}
	if retried.SessionKey != "wf-session-orig" {
		t.Fatalf("reopened session = %q, want the original session kept", retried.SessionKey)
	}
	if retried.Status != RunflowNodePending {
		t.Fatalf("reopened status = %q, want queued", retried.Status)
	}

	// 任务回到 running 且 started_at 已记录。
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.StartedAt == "" {
		t.Fatal("task started_at empty after reopen")
	}

	// driver 把重开的尝试跑在原会话上，跑完成功。
	idleCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := svc.WaitRunflowIdle(idleCtx, root.ID, run.TaskID); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
	if got := runner.sessions(); len(got) != 1 || got[0] != "wf-session-orig" {
		t.Fatalf("executed sessions = %v, want exactly one execution on the original session", got)
	}
	second, err := store.RunflowNodeByID(ctx, build.ID)
	if err != nil {
		t.Fatalf("RunflowNodeByID: %v", err)
	}
	if second.SessionKey != "wf-session-orig" {
		t.Fatalf("final session = %q, want the original session through the whole reopened attempt", second.SessionKey)
	}
	if second.Status != RunflowNodeSuccess {
		t.Fatalf("final status = %q, want success after the reopened attempt runs", second.Status)
	}
}

func TestSharedSessionNodesRunSeriallyWithOwnAttribution(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "s12-shared-task", "s12-shared-run", workflowCommentTestGraph)
	// 两个节点共享同一会话。
	build := startWorkflowAgentNode(t, store, run.ID, "build", "shared-session")
	review := startWorkflowAgentNode(t, store, run.ID, "review", "shared-session")

	sender := &recordingCommentSender{}
	svc.SetWorkflowCommentSender(sender)

	// 每个节点有自己的排队留言；评审节点有两条，验证节点内 FIFO。
	postTestComment(t, store, run.TaskID, "c-build", "给构建节点的指令", build.ID)
	postTestComment(t, store, run.TaskID, "c-review-1", "给评审节点的第一条", review.ID)
	postTestComment(t, store, run.TaskID, "c-review-2", "给评审节点的第二条", review.ID)

	// build 先收尾：只有 build 的留言按 FIFO 续聊进共享会话。
	buildNode, ok := run.Graph.node("build")
	if !ok {
		t.Fatal("build node missing from graph")
	}
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, buildNode, build,
		RunflowNodeSuccess, WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finish build: %v", err)
	}
	if len(sender.calls) != 1 {
		t.Fatalf("after build finish: %+v, want only build's message delivered", sender.calls)
	}
	if sender.calls[0].sessionKey != "shared-session" || sender.calls[0].message != "给构建节点的指令" {
		t.Fatalf("after build finish: %+v, want build's message on the shared session", sender.calls[0])
	}

	// review 收尾：它自己的两条按序到达，不掺入 build 的消息。
	reviewNode, ok := run.Graph.node("review")
	if !ok {
		t.Fatal("review node missing from graph")
	}
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, reviewNode, review,
		RunflowNodeSuccess, WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finish review: %v", err)
	}
	if len(sender.calls) != 3 {
		t.Fatalf("delivery calls = %d, want 3 (each message delivered exactly once)", len(sender.calls))
	}
	want := []string{"给构建节点的指令", "给评审节点的第一条", "给评审节点的第二条"}
	for i, message := range want {
		if sender.calls[i].sessionKey != "shared-session" || sender.calls[i].message != message {
			t.Fatalf("delivery[%d] = %+v, want %q on the shared session", i, sender.calls[i], message)
		}
	}

	// 归属：每条留言恰好被所属节点投递一次，没有跨节点串投。
}
