package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// questionJourneyNodeRunner 用脚本模拟三个并行 Agent 节点：
//   - node-a / node-b 第一次因临时上游 503 失败，第二次成功；
//   - node-c 第一次停在 waiting_user 等用户决定，收到答复后的第二次成功。
//
// 所有尝试都记录 prompt 与会话，用来证明用户答复真的进入了节点回合。
type questionJourneyNodeRunner struct {
	questions map[string]string
	mu        sync.Mutex
	attempts  map[string]int
	prompts   map[string][]string
}

func (r *questionJourneyNodeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	if key := strings.TrimSpace(exec.RunflowNode.SessionKey); key != "" {
		return key, nil
	}
	if key := strings.TrimSpace(exec.Node.ID); key != "" {
		return "question-journey-session:" + key, nil
	}
	return "question-journey-session:" + exec.RunflowNode.ID, nil
}

func (r *questionJourneyNodeRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	nodeID := exec.Node.ID
	r.mu.Lock()
	r.attempts[nodeID]++
	attempt := r.attempts[nodeID]
	r.prompts[nodeID] = append(r.prompts[nodeID], exec.Prompt)
	r.mu.Unlock()

	sessionKey := strings.TrimSpace(exec.RunflowNode.SessionKey)
	if q := r.questions[nodeID]; attempt == 1 && q != "" {
		return WorkflowNodeResult{SessionKey: sessionKey, Outcome: WorkflowNodeBlocked, Reason: q, Output: map[string]any{"question": q}}, nil
	}
	switch nodeID {
	case "node-a", "node-b":
		if attempt == 1 {
			return WorkflowNodeResult{}, errors.New("upstream 503 Service Unavailable: transient failure")
		}
		return WorkflowNodeResult{
			Outcome:    WorkflowNodeDone,
			SessionKey: sessionKey,
			Output:     map[string]any{"summary": nodeID + " recovered"},
		}, nil
	case "node-c":
		if attempt == 1 {
			return WorkflowNodeResult{
				Outcome:    WorkflowNodeBlocked,
				SessionKey: sessionKey,
				Reason:     "需要用户选择发布策略",
				Output:     map[string]any{"question": "发布策略选 A 还是 B？"},
			}, nil
		}
		return WorkflowNodeResult{
			Outcome:    WorkflowNodeDone,
			SessionKey: sessionKey,
			Output:     map[string]any{"summary": nodeID + " answered"},
		}, nil
	default:
		return WorkflowNodeResult{}, errors.New("unknown node " + nodeID)
	}
}

func (r *questionJourneyNodeRunner) attemptsFor(nodeID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts[nodeID]
}

func (r *questionJourneyNodeRunner) promptAt(nodeID string, index int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	prompts := r.prompts[nodeID]
	if index < 0 || index >= len(prompts) {
		return ""
	}
	return prompts[index]
}

func questionJourneyGraph() map[string]any {
	agentNode := func(id, prompt string) map[string]any {
		return map[string]any{
			"id":   id,
			"name": id,
			"kind": NodeKindAgent,
			"params": map[string]any{
				"prompt":           prompt,
				"model":            "sonnet",
				"writes_workspace": false,
			},
		}
	}
	return map[string]any{
		"nodes": []any{
			agentNode("node-a", "排查构建失败原因"),
			agentNode("node-b", "排查测试失败原因"),
			agentNode("node-c", "判断发布策略，信息不足时向用户确认"),
		},
		"edges": []any{},
	}
}

func waitQuestionJourneyDecisionCount(t *testing.T, f *routeFixture, want int) *RouterDecision {
	t.Helper()
	var found *RouterDecision
	waitForCondition(t, func() bool {
		decisions, err := NewRouterStore(f.store.db).ListDecisions(context.Background(), "task-1", 20, time.Time{})
		if err != nil || len(decisions) < want {
			return false
		}
		for _, d := range decisions[:want] {
			if d.Status == RouterDecisionApplying {
				return false
			}
		}
		// ListDecisions 按创建时间倒序（最新在前）。
		found = decisions[0]
		return true
	})
	return found
}

func waitQuestionJourneyRunflowNodes(t *testing.T, f *routeFixture, runID string, cond func([]RunflowNode) bool) []RunflowNode {
	t.Helper()
	var got []RunflowNode
	waitForCondition(t, func() bool {
		runs, err := f.store.ListRunflowNodes(context.Background(), runID)
		if err != nil {
			return false
		}
		if !cond(runs) {
			return false
		}
		got = runs
		return true
	})
	return got
}

// latestRunflowNodeByNode 取每个逻辑节点的行。唯一 Node 模型下一节点一行，
// 首见即唯一；就地重排只改代数与会话，不产生新行。
func latestRunflowNodeByNode(runs []RunflowNode) map[string]RunflowNode {
	out := map[string]RunflowNode{}
	for _, nr := range runs {
		if _, ok := out[nr.NodeID]; !ok {
			out[nr.NodeID] = nr
		}
	}
	return out
}

func questionJourneyDecisionFailure(decision *RouterDecision) string {
	if decision == nil {
		return "decision missing"
	}
	raw, _ := json.Marshal(map[string]any{
		"status": decision.Status,
		"error":  decision.Error,
		"kind":   decision.TriggerKind,
		"acts":   decision.Actions,
	})
	return string(raw)
}

// S12 场景 3：多个并行节点同时遇到问题，Router 自行重试修复其中两个，只在
// 关键决策点向用户提出一个问题；用户答复后 Router 把答复交给等待节点并收口。
//
// 全程使用真实隔离库、真实 Router 工具面与真实 workflow 引擎：
//  1. 用户留言 → Router 调 router_start_runflow 启动三节点并行图；
//  2. node-a / node-b 首轮 503 失败、node-c 停在 waiting_user；
//  3. run_failed 事件回合里 Router 调两次 router_resume_node 自行修复 a/b；
//  4. worker_request 事件回合里 Router 调 router_ask_user，仅落一张提问卡；
//  5. 用户通过 AnswerQuestionCard 回答 → Router 调 router_answer_ask，
//     node-c 带答复进入第二次尝试并成功，运行整体成功。
func TestRouterQuestionJourneyMultiNodeOnlyOneUserQuestion(t *testing.T) {
	ctx := context.Background()
	f, runner := newQuestionJourney(t)
	f.svc.SetWorkflowNodeRunner(runner)
	f.agent.resolveCall = resolveNodeAskArgs(f.store, "task-1")

	f.agent.steps = [][]scriptedRouterCall{
		{{
			tool: "router_start_runflow",
			args: map[string]any{
				"reason": "三节点并行排查，先让节点自己定位",
				"graph":  questionJourneyGraph(),
			},
		}},
		{
			{
				tool: "router_resume_node",
				args: map[string]any{"node_id": "node-a", "reason": "上游 503 临时故障，自动重试"},
			},
			{
				tool: "router_resume_node",
				args: map[string]any{"node_id": "node-b", "reason": "上游 503 临时故障，自动重试"},
			},
		},
		{{
			tool: "router_ask_user",
			args: map[string]any{
				"question": "发布策略选 A 还是 B？",
				"options":  []any{"A", "B"},
			},
		}},
		{{
			tool: "router_answer_ask", args: map[string]any{"ask_id": "auto-node:node-c", "answers": map[string]any{"q_0": "用户选择：A"}},
		}},
	}

	// 1. 用户留言由真实 route 路径触发 Router，Router 调真实工具启动工作流。
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "并行排查三个问题，能自己解决的就解决", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	first := waitQuestionJourneyDecisionCount(t, f, 1)
	waitRouterLaneIdle(t, f.router, "task-1", true)
	if first.Status != RouterDecisionApplied || len(first.Actions) != 1 || first.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("initial decision = %s", questionJourneyDecisionFailure(first))
	}

	// 2. 三节点并行首轮：a/b 失败，c 停在等待回答（pending + awaiting_answer）。
	var runID string
	waitForCondition(t, func() bool {
		runs := f.runs(t)
		if len(runs) != 1 {
			return false
		}
		runID = runs[0].ID
		return true
	})
	initial := waitQuestionJourneyRunflowNodes(t, f, runID, func(runs []RunflowNode) bool {
		if len(runs) != 3 {
			return false
		}
		latest := latestRunflowNodeByNode(runs)
		return latest["node-a"].Status == RunflowNodeFail &&
			latest["node-b"].Status == RunflowNodeFail &&
			latest["node-c"].Status == RunflowNodePending &&
			latest["node-c"].PendingReason == RunflowNodePendingReasonAwaitingAnswer
	})
	waitRuntimeIdle(t, f.svc, f.rootID, "task-1")
	latest := latestRunflowNodeByNode(initial)
	if ProjectStatusFromRun(mustRun(t, f.store, runID)) != runflowStateFailed {
		t.Fatalf("initial run projection = %q, want fail", ProjectStatusFromRun(mustRun(t, f.store, runID)))
	}
	if len(latest) != 3 {
		t.Fatalf("initial rows per node != 3 (unique model violated): %+v", latest)
	}
	waitingC := latest["node-c"]

	// 3. 扫描出 run_failed 事件；Router 在事件回合自行重试 a/b，不打扰用户。
	scan, err := f.svc.ScanRouterEventSources(ctx, f.rootID, time.Now().UTC())
	if err != nil {
		t.Fatalf("ScanRouterEventSources: %v", err)
	}
	// run_failed 可能已经由结算钩子写入账本，扫描这里只是兜底；两种来源都认。
	var failedEvent *RouterEvent
	for i := range scan.Produced {
		if scan.Produced[i].Kind == RouterEventRunFailed && scan.Produced[i].RunID == runID {
			ev := scan.Produced[i]
			failedEvent = &ev
		}
	}
	storedEvents, err := NewRouterStore(f.store.db).ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if failedEvent == nil {
		for i := range storedEvents {
			if storedEvents[i].Kind == RouterEventRunFailed && storedEvents[i].RunID == runID {
				ev := storedEvents[i]
				failedEvent = &ev
			}
		}
	}
	if failedEvent == nil {
		t.Fatalf("no run_failed event produced or stored for run %s: produced=%+v stored=%+v (notes=%v)", runID, scan.Produced, storedEvents, scan.Notes)
	}
	{
		n := 0
		for _, ev := range storedEvents {
			if ev.Kind == RouterEventRunFailed && ev.RunID == runID {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("after initial scan run_failed events = %d, want 1: produced=%+v stored=%+v", n, scan.Produced, storedEvents)
		}
	}
	if failedEvent.Status == RouterEventPending {
		if _, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil {
			t.Fatalf("ConsumeRouterEvents(run_failed): %v", err)
		}
	}
	second := waitQuestionJourneyDecisionCount(t, f, 2)
	waitRouterLaneIdle(t, f.router, "task-1", true)
	if second.Status != RouterDecisionApplied {
		t.Fatalf("run_failed decision = %s", questionJourneyDecisionFailure(second))
	}
	retried := 0
	for _, action := range second.Actions {
		if action.Kind == RouterActionRetryNode {
			retried++
		}
	}
	if retried != 2 {
		t.Fatalf("run_failed actions = %s, want 2 retry_node", questionJourneyDecisionFailure(second))
	}
	if prompt, ok := f.agent.lastPrompt(); !ok || !strings.Contains(prompt, "node-a") || !strings.Contains(prompt, "node-b") {
		t.Fatalf("run_failed turn prompt missing failed node evidence: ok=%v prompt=%s", ok, prompt)
	}
	// 用户还没被提问：此时只有一条普通用户留言，没有任何提问真值。
	activities, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List activities: %v", err)
	}
	if countActivityType(activities, ActivityTypeQuestion) != 0 {
		t.Fatalf("question card appeared before Router needed user input")
	}
	if earlyAsks, askErr := openRouterQuestionAsks(t, f, "task-1"); askErr != nil || len(earlyAsks) != 0 {
		t.Fatalf("router asks before question turn = %d (err=%v), want 0", len(earlyAsks), askErr)
	}

	// a/b 的第二次尝试成功；c 仍停在 waiting_user，等用户唯一关键决定。
	waitForCondition(t, func() bool {
		return runner.attemptsFor("node-a") == 2 && runner.attemptsFor("node-b") == 2 && runner.attemptsFor("node-c") == 1
	})
	recovered := waitQuestionJourneyRunflowNodes(t, f, runID, func(runs []RunflowNode) bool {
		latest := latestRunflowNodeByNode(runs)
		return latest["node-a"].Status == RunflowNodeSuccess &&
			latest["node-b"].Status == RunflowNodeSuccess &&
			latest["node-c"].Status == RunflowNodePending
	})
	waitRuntimeIdle(t, f.svc, f.rootID, "task-1")
	if got := latestRunflowNodeByNode(recovered)["node-c"]; got.ID != waitingC.ID || got.Status != RunflowNodePending {
		t.Fatalf("node-c changed unexpectedly after a/b retries: %+v", got)
	}
	events, err := NewRouterStore(f.store.db).ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask after retry: %v", err)
	}
	if n := countQuestionJourneyEvents(events, RouterEventRunFailed, runID); n != 1 {
		t.Fatalf("after retry run_failed events = %d, want 1: %+v", n, events)
	}

	// 4. node-c 的 worker_request 事件到达：Router 只提一个关键问题。
	if _, err := f.svc.AppendWorkerRequestEvent(ctx, f.rootID, "task-1", runID, "", WorkerRequestPayload{
		WorkerSessionKey: waitingC.SessionKey,
		RunflowNodeID:    waitingC.ID,
		RequestedAction:  "ask_user",
		Reason:           "node-c 需要用户决定发布策略",
		Params:           map[string]any{"question": "发布策略选 A 还是 B？", "options": []string{"A", "B"}},
	}); err != nil {
		t.Fatalf("AppendWorkerRequestEvent: %v", err)
	}
	third := waitQuestionJourneyDecisionCount(t, f, 3)
	waitRouterLaneIdle(t, f.router, "task-1", true)
	if third.Status != RouterDecisionApplied || len(third.Actions) != 1 || third.Actions[0].Kind != RouterActionAskUser {
		t.Fatalf("worker_request decision = %s", questionJourneyDecisionFailure(third))
	}
	if prompt, ok := f.agent.lastPrompt(); !ok || !strings.Contains(prompt, "node-c") {
		t.Fatalf("worker_request turn prompt missing node-c: ok=%v prompt=%s", ok, prompt)
	}
	openAsks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(openAsks) != 1 {
		t.Fatalf("open router asks = %d, want exactly 1", len(openAsks))
	}
	ask := openAsks[0]
	if len(ask.Questions) == 0 || !strings.Contains(ask.Questions[0].Question, "发布策略选 A 还是 B") {
		t.Fatalf("router ask = %+v", ask)
	}

	// 5. 用户走统一答复入口回答：待办收成 delivered，答案落成下一条用户留言，
	// 由留言调度触发 Router 用户回合。
	if _, _, err := f.activity.AnswerQuestionCard(ctx, "task-1", ask.ID, map[string]string{"q_0": "A"}); err != nil {
		t.Fatalf("AnswerQuestionCard: %v", err)
	}
	delivered, err := NewPendingAskStore(f.store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("reload delivered ask: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("delivered ask status = %q, want delivered", delivered.Status)
	}
	fourth := waitQuestionJourneyDecisionCount(t, f, 4)
	waitRouterLaneIdle(t, f.router, "task-1", true)
	if fourth.Status != RouterDecisionApplied || len(fourth.Actions) != 1 || fourth.Actions[0].Kind != RouterActionAnswerWaiting {
		decisions, _ := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
		events, _ := NewRouterStore(f.store.db).ListEventsByTask(ctx, "task-1")
		summary := make([]string, 0, len(decisions))
		for _, decision := range decisions {
			summary = append(summary, questionJourneyDecisionFailure(decision))
		}
		eventSummary := make([]string, 0, len(events))
		for _, ev := range events {
			eventSummary = append(eventSummary, string(ev.Kind)+":"+ev.RunID+":"+ev.InstanceKey+":"+ev.TurnID+":"+string(ev.Status))
		}
		t.Fatalf("answer decision = %s\ndecisions=%s\nevents=%s", questionJourneyDecisionFailure(fourth), strings.Join(summary, "\n"), strings.Join(eventSummary, "\n"))
	}
	if prompt, ok := f.agent.lastPrompt(); !ok || !strings.Contains(prompt, "用户选择") && !strings.Contains(prompt, "发布策略") {
		// 用户答复原文由 AnswerQuestionCard 拼进用户留言；至少应进入本轮 prompt。
		t.Fatalf("answer turn prompt missing user answer: ok=%v prompt=%s", ok, prompt)
	}

	// node-c 带着用户答复进入第二次尝试；a/b/c 全部成功，运行整体成功。
	waitForCondition(t, func() bool { return runner.attemptsFor("node-c") >= 2 })
	finalRuns := waitQuestionJourneyRunflowNodes(t, f, runID, func(runs []RunflowNode) bool {
		latest := latestRunflowNodeByNode(runs)
		return latest["node-a"].Status == RunflowNodeSuccess &&
			latest["node-b"].Status == RunflowNodeSuccess &&
			latest["node-c"].Status == RunflowNodeSuccess
	})
	waitRuntimeIdle(t, f.svc, f.rootID, "task-1")

	final := latestRunflowNodeByNode(finalRuns)
	if len(finalRuns) != 3 {
		t.Fatalf("expected three logical nodes, got %d", len(finalRuns))
	}
	for id, before := range latest {
		after := final[id]
		if after.ID != before.ID || after.ExecutionGen != before.ExecutionGen+1 {
			t.Fatalf("%s: unexpected retry %s/%d", id, after.ID, after.ExecutionGen)
		}
	}
	if final["node-c"].SessionKey == "" || final["node-c"].SessionKey != waitingC.SessionKey {
		t.Fatalf("node-c answer session = %q, want continue %q", final["node-c"].SessionKey, waitingC.SessionKey)
	}
	answerPrompt := runner.promptAt("node-c", 1)
	if !strings.Contains(answerPrompt, "用户选择：A") {
		t.Fatalf("node-c second attempt prompt missing user answer:\n%s", answerPrompt)
	}
	run := mustRun(t, f.store, runID)
	if got := ProjectStatusFromRun(run); got != StatusSuccess {
		t.Fatalf("final run projection = %q, want success", got)
	}
	finalTask, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if finalTask.Status != StatusPending {
		t.Fatalf("final task status = %q, want waiting_user (reviewable)", finalTask.Status)
	}

	// 全程用户只被问了一个问题；答复后没有遗留待答，也没有重复问题；提问全程
	// 不写活动行 —— 真值只在 pending_asks 与 message_queue 里。
	allAsks, err := NewPendingAskStore(f.store.db).ListPendingAsks(ctx, PendingAskFilter{
		TaskID: "task-1", Kind: PendingAskKindQuestion, Source: PendingAskSourceRouter,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks final: %v", err)
	}
	if len(allAsks) != 1 {
		t.Fatalf("router question asks = %d, want exactly 1", len(allAsks))
	}
	openAsks, err = openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks final: %v", err)
	}
	if len(openAsks) != 0 {
		t.Fatalf("open router asks after answer = %d, want 0", len(openAsks))
	}
	activities, err = NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("List final activities: %v", err)
	}
	if got := countActivityType(activities, ActivityTypeQuestion); got != 0 {
		t.Fatalf("question activity rows = %d, want 0 (questions live only in pending_asks)", got)
	}
	if got := runner.attemptsFor("node-c"); got != 2 {
		t.Fatalf("node-c attempts = %d, want 2 (no duplicate wake/retry)", got)
	}
	if got := runner.attemptsFor("node-a"); got != 2 {
		t.Fatalf("node-a attempts = %d, want 2", got)
	}
	if got := runner.attemptsFor("node-b"); got != 2 {
		t.Fatalf("node-b attempts = %d, want 2", got)
	}
}
