package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// router_answer_ask 是「答复真的落进节点」的写入工具：它把用户的
// 回答绑到那个停在 waiting_user 的 Agent 节点上，由服务建下一次尝试带着答复重跑。
//
// 闸门必须在**当轮**判掉。回合末的 validateRouterActions 拒绝会让整条决策
// rejected，随后 fallbackRoute 回落旧路径并 supersede 整条 Run —— 2026-11-19
// task_2ea72d70e560f8e3 的勘察结论就是这么被作废的（见 dad415bf）。

// seedBlockedRunflowNode 造一个与线上同形的节点行：Agent 交回 blocked，节点行停在
// waiting_user，输出里带着它当时问用户的问题。
func seedBlockedRunflowNode(t *testing.T, store *TaskStore, run *Runflow, nodeID, reason string) RunflowNode {
	t.Helper()
	node, ok := run.Graph.node(nodeID)
	if !ok {
		t.Fatalf("graph has no node %q", nodeID)
	}
	nr := workflowAttemptRunflowNode(run, node)
	nr.Status = RunflowNodeWaitingUser
	nr.Output = map[string]any{"outcome": "blocked", "reason": reason}
	if _, _, err := store.CommitWorkflowNodeTransition(context.Background(), run, WorkflowNodeTransition{
		RunflowNode: nr, EventType: WorkflowEventNodeBlocked,
		EventPayload: map[string]any{"outcome": "blocked", "reason": reason},
	}); err != nil {
		t.Fatalf("CommitWorkflowNodeTransition(%s): %v", nodeID, err)
	}
	return nr
}

// seedBlockedAttempt 在 seedBlockedRunflowNode 之上再落一行同节点的后续等待尝试，
// 复现「历史行永久停在 waiting_user」的线上形态。
func seedBlockedAttempt(t *testing.T, store *TaskStore, run *Runflow, nodeID, reason string, attempt int, prevID string) RunflowNode {
	t.Helper()
	node, ok := run.Graph.node(nodeID)
	if !ok {
		t.Fatalf("graph has no node %q", nodeID)
	}
	nr := workflowAttemptRunflowNode(run, node)
	nr.ID = runflowNodeID(run.ID, nodeID, "", 0, attempt)
	nr.Attempt = attempt
	nr.PrevAttemptID = prevID
	nr.Status = RunflowNodeWaitingUser
	nr.Output = map[string]any{"outcome": "blocked", "reason": reason}
	if _, _, err := store.CommitWorkflowNodeTransition(context.Background(), run, WorkflowNodeTransition{
		RunflowNode: nr, EventType: WorkflowEventNodeBlocked,
		EventPayload: map[string]any{"outcome": "blocked", "reason": reason},
	}); err != nil {
		t.Fatalf("CommitWorkflowNodeTransition(%s#%d): %v", nodeID, attempt, err)
	}
	return nr
}

func answerToolHandler(t *testing.T, env *routerToolEnv) func(nodeID string) error {
	t.Helper()
	var spec *RouterToolSpec
	for _, candidate := range env.tools() {
		if candidate.Name == "router_answer_ask" {
			spec = &candidate
		}
	}
	if spec == nil {
		t.Fatal("router_answer_ask is not exposed")
	}
	return func(nodeID string) error {
		args := map[string]any{"body": "我希望是A", "reason": "回答停住的节点", "session_mode": RouterSessionModeContinue}
		if nodeID != "" {
			args["node_id"] = nodeID
		}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		_, err = spec.Handler(context.Background(), raw)
		return err
	}
}

func TestRouterAnswerWaitingNodeToolGate(t *testing.T) {
	ctx := context.Background()

	t.Run("no_waiting_node_explains", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-none", "run-answer-none", workflowCommentTestGraph)
		brief := briefFor(t, store, run.TaskID)
		err := answerToolHandler(t, &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})})("")
		if err == nil || !strings.Contains(err.Error(), "没有停住") {
			t.Fatalf("err = %v, want an explanation that nothing is waiting", err)
		}
	})

	t.Run("human_gate_points_at_approval", func(t *testing.T) {
		store, svc, run, _ := newWorkflowCommentFixture(t, "task-answer-gate", "run-answer-gate", humanGateGraph())
		if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
			t.Fatalf("AdvanceRunflow: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		err := answerToolHandler(t, &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})})("")
		if err == nil || !strings.Contains(err.Error(), "审批") {
			t.Fatalf("err = %v, want the approval-gate rejection", err)
		}
	})

	t.Run("several_waiting_nodes_need_a_target", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-two", "run-answer-two", workflowCommentTestGraph)
		seedBlockedRunflowNode(t, store, run, "build", "等用户选 A 还是 B")
		review := seedBlockedRunflowNode(t, store, run, "review", "等用户确认范围")
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusWaitingUser, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
		err := answerToolHandler(t, env)("")
		if err == nil || !strings.Contains(err.Error(), "build") || !strings.Contains(err.Error(), "review") {
			t.Fatalf("err = %v, want both candidate node ids listed", err)
		}
		if err := answerToolHandler(t, env)("review"); err != nil {
			t.Fatalf("answering the explicitly named node: %v", err)
		}
		actions := env.collector.snapshot()
		if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].RunflowNodeID != review.ID {
			t.Fatalf("actions = %#v, want one answer bound to %s", actions, review.ID)
		}
	})

	// 一条 lane 在跑、另一条等答复，是并行 lane 的常态。全局 running>0 一律拒
	// 曾让 Router 只能等全部停稳才能回话（现场：P2 wave 4 三设备并行）。现在
	// 答复照常绑定那条 waiting 的节点，在跑的节点不被打扰。
	t.Run("running_lane_does_not_block_answering_another", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-busy", "run-answer-busy", workflowCommentTestGraph)
		blocked := seedBlockedRunflowNode(t, store, run, "build", "等用户选 A 还是 B")
		startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
		if err := answerToolHandler(t, env)("build"); err != nil {
			t.Fatalf("answering the waiting node while another lane runs: %v", err)
		}
		actions := env.collector.snapshot()
		if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].RunflowNodeID != blocked.ID {
			t.Fatalf("actions = %#v, want one answer bound to %s", actions, blocked.ID)
		}
	})

	t.Run("single_waiting_node_is_recorded", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-one", "run-answer-one", workflowCommentTestGraph)
		blocked := seedBlockedRunflowNode(t, store, run, "build", "等用户选 A 还是 B")
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusWaitingUser, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
		if err := answerToolHandler(t, env)(""); err != nil {
			t.Fatalf("answer against the single waiting node: %v", err)
		}
		actions := env.collector.snapshot()
		if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].Body != "我希望是A" || actions[0].RunflowNodeID != blocked.ID {
			t.Fatalf("actions = %#v, want one answer bound to %s", actions, blocked.ID)
		}
	})

	// 同一节点反复 blocked 时历史行都停在 waiting_user。工具必须绑定该节点的
	// **最新**尝试：绑定旧行会让服务把每条新答复都当成上一次的重放（#152）。
	t.Run("repeated_waiting_rows_bind_latest_attempt", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-repeat", "run-answer-repeat", workflowCommentTestGraph)
		seedBlockedRunflowNode(t, store, run, "build", "先选 A 还是 B")
		latest := seedBlockedAttempt(t, store, run, "build", "再确认范围", 2, runflowNodeID(run.ID, "build", "", 0, 1))
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusWaitingUser, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		for _, name := range []string{"", "build", runflowNodeID(run.ID, "build", "", 0, 1)} {
			env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
			if err := answerToolHandler(t, env)(name); err != nil {
				t.Fatalf("answer target %q: %v", name, err)
			}
			actions := env.collector.snapshot()
			if len(actions) != 1 || actions[0].RunflowNodeID != latest.ID {
				t.Fatalf("target %q recorded %#v, want the latest attempt %s", name, actions, latest.ID)
			}
		}
	})
}

// 运行期事件回合的 brief 曾经整段跳过目标解析，理由是「事件 brief 没有活动节点
// 清单」。那理由现在不成立了：事件 brief 挂 event_run（权限收敛那一轮），目标
// 解析在事件回合里是可用的。丢掉的后果是模型点名的 node_id 到不了 apply：
// 一个候选时答复悄悄落到模型没点名的节点上，多个候选时即便模型点了名也报
// 「N 个节点在等，请点名」——工具说明承诺的消歧能力在事件回合里是假的。
func TestRouterAnswerWaitingNodeKeepsNamedTargetOnEventTurns(t *testing.T) {
	ctx := context.Background()

	newEventBrief := func(t *testing.T, store *TaskStore, run *Runflow) *SituationBrief {
		t.Helper()
		brief := briefFor(t, store, run.TaskID)
		brief.Event = &RouterBriefEvent{ID: "ev-answer", RunID: run.ID}
		brief.EventRun = &RouterBriefRun{ID: run.ID}
		return brief
	}

	t.Run("named_node_wins_over_the_only_candidate", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-event-one", "run-answer-event-one", workflowCommentTestGraph)
		blocked := seedBlockedRunflowNode(t, store, run, "build", "等用户选 A 还是 B")
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusWaitingUser, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		env := &routerToolEnv{store: store, brief: newEventBrief(t, store, run), collector: newRouterTurnCollector(RouterConfig{})}
		// 只有一个候选，但模型点名的是另一个节点：不能把答复倒进 build。
		if err := answerToolHandler(t, env)("review"); err == nil {
			t.Fatal("answering a node that is not waiting: want a rejection, got success")
		}
		if actions := env.collector.snapshot(); len(actions) != 0 {
			t.Fatalf("actions = %#v, want nothing recorded for a node that is not waiting", actions)
		}
		// 点名那个真在等的节点，必须绑到它。
		if err := answerToolHandler(t, env)("build"); err != nil {
			t.Fatalf("answering the named waiting node: %v", err)
		}
		actions := env.collector.snapshot()
		if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].RunflowNodeID != blocked.ID {
			t.Fatalf("actions = %#v, want one answer bound to %s", actions, blocked.ID)
		}
	})

	t.Run("named_node_resolves_when_several_wait", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-event-two", "run-answer-event-two", workflowCommentTestGraph)
		seedBlockedRunflowNode(t, store, run, "build", "等用户选 A 还是 B")
		review := seedBlockedRunflowNode(t, store, run, "review", "等用户确认范围")
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusWaitingUser, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		env := &routerToolEnv{store: store, brief: newEventBrief(t, store, run), collector: newRouterTurnCollector(RouterConfig{})}
		if err := answerToolHandler(t, env)("review"); err != nil {
			t.Fatalf("answering the explicitly named node on an event turn: %v", err)
		}
		actions := env.collector.snapshot()
		if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].RunflowNodeID != review.ID {
			t.Fatalf("actions = %#v, want one answer bound to %s", actions, review.ID)
		}
	})
}

// gateAndAnswerableGraph 是「一条 lane 等审批、另一条 lane 的 Agent 节点等答复」
// 的并行形态。审批那道全局否决只该拦「拿普通留言当批准」，不该因为别处有待批的
// 门禁就把一个点名等答复的 Agent 节点也一起挡掉 —— 候选集只收 Agent 节点
// （resolveAnswerTarget 的 NodeKindAgent 过滤），点名的目标永远不可能是门禁。
func gateAndAnswerableGraph() WorkflowDefinition {
	return WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
		},
	}
}

func TestRouterAnswerWaitingNodeNamesTargetEvenWhileAGateWaits(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-gate-parallel", "run-answer-gate-parallel", gateAndAnswerableGraph())
	seed := func(nodeID, reason string) RunflowNode {
		t.Helper()
		node, ok := run.Graph.node(nodeID)
		if !ok {
			t.Fatalf("graph has no node %q", nodeID)
		}
		nr := workflowAttemptRunflowNode(run, node)
		nr.Status = RunflowNodeWaitingUser
		nr.Output = map[string]any{"outcome": "blocked", "reason": reason}
		if _, _, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
			RunflowNode: nr, EventType: WorkflowEventNodeBlocked,
			EventPayload: map[string]any{"outcome": "blocked", "reason": reason},
		}); err != nil {
			t.Fatalf("CommitWorkflowNodeTransition(%s): %v", nodeID, err)
		}
		return nr
	}
	gate := seed("gate", "等批准")
	build := seed("build", "等用户选 A 还是 B")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusWaitingUser, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	brief := briefFor(t, store, run.TaskID)
	// 没点名：审批待批时普通留言仍不能替代批准。
	env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	if err := answerToolHandler(t, env)(""); err == nil || !strings.Contains(err.Error(), "审批") {
		t.Fatalf("unnamed err = %v, want the approval-gate rejection", err)
	}
	// 点名了等答复的 Agent 节点：门禁在另一条 lane 上不该挡住它。
	eventBrief := brief
	eventBrief.Event = &RouterBriefEvent{ID: "ev-gate-parallel", RunID: run.ID}
	eventBrief.EventRun = &RouterBriefRun{ID: run.ID}
	env = &routerToolEnv{store: store, brief: eventBrief, collector: newRouterTurnCollector(RouterConfig{})}
	if err := answerToolHandler(t, env)("build"); err != nil {
		t.Fatalf("answering the named agent node while a gate waits: %v", err)
	}
	actions := env.collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].RunflowNodeID != build.ID {
		t.Fatalf("actions = %#v, want one answer bound to %s（不是门禁 %s）", actions, build.ID, gate.ID)
	}
}
