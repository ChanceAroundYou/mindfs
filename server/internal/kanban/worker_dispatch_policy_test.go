package kanban

import (
	"context"
	"strings"
	"testing"
)

func TestWorkerDispatchDefaultsByConnector(t *testing.T) {
	for _, tc := range []struct{ agent, want string }{
		{"", "haiku"}, {"claude", "haiku"}, {"dsh", "haiku"},
		{"codex", ""}, {"agy", ""}, {"custom", ""}, {NodeAgentAuto, ""},
	} {
		graph := builtinWorkflowGraph(TurnSelection{Agent: tc.agent}, "brief")
		profile := graph.AgentProfileFor(graph.Nodes[0])
		if profile.Model != tc.want {
			t.Errorf("agent %q model = %q, want %q", tc.agent, profile.Model, tc.want)
		}
		if tc.agent == NodeAgentAuto {
			if _, err := ResolveNodeAgentProfile(profile); err == nil {
				t.Error("auto without a concrete model must not silently select a connector")
			}
		}
	}
}

func TestWorkerDispatchContinuationHonorsExplicitModel(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "prior-task", "prior-run")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err != nil {
		t.Fatal(err)
	}
	activity := NewActivityService(store, nil, nil)
	for _, tc := range []struct{ model, want string }{
		{"", "sonnet"}, {"haiku", "haiku"}, {"default", "default"},
	} {
		got := activity.resolveBuiltInSelection(ctx, run.TaskID, TurnSelection{Model: tc.model})
		if got.Agent != "claude" || got.Model != tc.want {
			t.Errorf("continuation with %q = %+v, want claude/%s", tc.model, got, tc.want)
		}
	}
}

func TestWorkerDispatchRetryKeepsFrozenChoiceUntilExplicitEdit(t *testing.T) {
	graph := builtinWorkflowGraph(TurnSelection{}, "brief")
	run := &Runflow{Graph: graph}
	row := RunflowNode{NodeID: graph.Nodes[0].ID, Agent: "claude", Model: "sonnet", CapabilityBasis: "{}"}
	if got := runflowNodeModelForAttempt(run, row); got != "sonnet" {
		t.Errorf("implicit retry model = %q, want previously frozen sonnet", got)
	}
	run.Graph.Nodes[0].Params["model"] = "haiku"
	if got := runflowNodeModelForAttempt(run, row); got != "haiku" {
		t.Errorf("explicit retry model = %q, want haiku", got)
	}
}

func TestRouterWorkerDispatchInstructions(t *testing.T) {
	prompt := RouterDeveloperInstructions()
	for _, rule := range []string{"常规工作优先", "haiku", "独立验收", "写入范围", "首个业务反例", "模型请求数", "工具调用数"} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("Router instructions missing %q", rule)
		}
	}
}
