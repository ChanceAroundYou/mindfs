package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func answerToolHandler(t *testing.T, env *routerToolEnv) func(args map[string]any) (string, error) {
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
	return func(args map[string]any) (string, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		return spec.Handler(context.Background(), raw)
	}
}

// router_answer_ask 只能回答统一 PendingAsk 的 ask_id；旧的 node_id/body/session_mode
// 兼容入口必须当轮拒绝，不能落成没有 ask_id 的 answer_ask 动作。
func TestRouterAnswerWaitingNodeToolGate(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-unified", "run-answer-unified", workflowCommentTestGraph)
	brief := briefFor(t, store, run.TaskID)
	env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	call := answerToolHandler(t, env)

	if _, err := call(map[string]any{"body": "我希望是A", "node_id": "build", "session_mode": RouterSessionModeContinue}); err == nil || !strings.Contains(err.Error(), "ask_id") {
		t.Fatalf("legacy answer err = %v, want ask_id required", err)
	}
	ask := seedLiveNodeAsk(t, store, run.TaskID, "ask-unified-1")
	out, err := call(map[string]any{"ask_id": ask.ID, "answers": map[string]any{"q_0": "A"}})
	if err != nil {
		t.Fatalf("answer ask_id: %v (%s)", err, out)
	}
	actions := env.collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].AskID != ask.ID ||
		actions[0].Answers["q_0"] != "A" {
		t.Fatalf("actions = %#v, want answer bound to ask %s", actions, ask.ID)
	}

	if _, err := NewPendingAskStore(store.db).EndPendingAsk(ctx, ask.ID, PendingAskEnd{Outcome: PendingAskEndCancelled, Reason: "cancel", ActorRole: PendingAskActorUser}); err != nil {
		t.Fatalf("EndPendingAsk: %v", err)
	}
	if _, err := call(map[string]any{"ask_id": ask.ID, "answers": map[string]any{"q_0": "A"}}); err == nil || !strings.Contains(err.Error(), "已关闭") {
		t.Fatalf("closed ask err = %v, want closed rejection", err)
	}
}

// 事件回合同样没有旧的 node_id 兜底；回复只能带 ask_id。
func TestRouterAnswerAskToolRejectsLegacyTargetOnEventTurns(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-event", "run-answer-event", workflowCommentTestGraph)
	brief := briefFor(t, store, run.TaskID)
	env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	call := answerToolHandler(t, env)
	if _, err := call(map[string]any{"body": "我希望是A", "node_id": "build", "session_mode": RouterSessionModeContinue}); err == nil {
		t.Fatal("answer tool accepted a named node without ask_id")
	}
	if got := env.collector.snapshot(); len(got) != 0 {
		t.Fatalf("legacy call recorded actions = %#v, want none", got)
	}
}

// 审批门禁与待答 Ask 并存时，回答工具按 ask_id 正常记录动作，不因门禁存在而拒绝。
func TestRouterAnswerAskToolUsesAskIDWhileAGateWaits(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-answer-gate", "run-answer-gate", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	ask := seedLiveNodeAsk(t, store, run.TaskID, "ask-gate-parallel")
	brief := briefFor(t, store, run.TaskID)
	env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	if _, err := answerToolHandler(t, env)(map[string]any{"ask_id": ask.ID, "answers": map[string]any{"q_0": "A"}}); err != nil {
		t.Fatalf("answer ask while gate waits: %v", err)
	}
	actions := env.collector.snapshot()
	if len(actions) != 1 || actions[0].AskID != ask.ID {
		t.Fatalf("actions = %#v, want one answer bound to %s", actions, ask.ID)
	}
}
