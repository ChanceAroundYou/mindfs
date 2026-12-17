package kanban

import (
	"context"
	"encoding/json"
	"testing"
)

func inspectRunGraphPayload(t *testing.T, env *routerToolEnv, raw string) map[string]any {
	t.Helper()
	tool := toolByName(t, env, "router_inspect_runflow")
	// 合并后的工具默认 view=evidence；图视图必须显式带 view=graph。
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatalf("args: %v", err)
	}
	args["view"] = "graph"
	merged, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out, err := tool.Handler(context.Background(), merged)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("decode: %v out=%s", err, out)
	}
	return payload
}

func TestRouterBriefCarriesRunRevision(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-brief-rev", "run-brief-rev", twoAgentGraph())
	brief := briefFor(t, store, run.TaskID)
	if brief.LatestRun == nil || brief.LatestRun.Revision != run.Revision {
		t.Fatalf("latest run revision = %+v want %d", brief.LatestRun, run.Revision)
	}
}

func TestRouterInspectRunGraphShowsTopology(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-inspect-graph", "run-inspect-graph", twoAgentGraph())
	env := patchRunToolEnv(t, store, run.TaskID)
	payload := inspectRunGraphPayload(t, env, `{}`)
	if int(payload["revision"].(float64)) != run.Revision {
		t.Fatalf("revision=%v want %d", payload["revision"], run.Revision)
	}
	nodes, _ := payload["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("nodes=%v", nodes)
	}
	edges, _ := payload["edges"].([]any)
	if len(edges) != 1 {
		t.Fatalf("edges=%v", edges)
	}
	first := nodes[0].(map[string]any)
	if first["frozen"] != false {
		t.Fatalf("pending node reported frozen: %v", first)
	}
}

func TestRouterInspectRunGraphReportsFrozenNodes(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-inspect-frozen", "run-inspect-frozen", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "session-inspect")
	env := patchRunToolEnv(t, store, run.TaskID)
	payload := inspectRunGraphPayload(t, env, `{"node_id":"execute"}`)
	nodes, _ := payload["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("nodes=%v", nodes)
	}
	if nodes[0].(map[string]any)["frozen"] != true {
		t.Fatalf("started node not frozen: %v", nodes[0])
	}
}

func TestRouterInspectRunGraphLoopInner(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-inspect-loop", "run-inspect-loop", loopPatchBase())
	env := patchRunToolEnv(t, store, run.TaskID)
	payload := inspectRunGraphPayload(t, env, `{"parent_id":"loop1","node_id":"ia","include_prompt":true}`)
	nodes, _ := payload["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("nodes=%v", nodes)
	}
	node := nodes[0].(map[string]any)
	if node["parent_id"] != "loop1" || node["node_id"] != "ia" {
		t.Fatalf("node=%v", node)
	}
	if message, _ := node["message"].(string); message == "" {
		t.Fatalf("message missing: %v", node)
	}
	edges, _ := payload["edges"].([]any)
	if len(edges) != 1 {
		t.Fatalf("inner edges=%v", edges)
	}
	if edges[0].(map[string]any)["parent_id"] != "loop1" {
		t.Fatalf("edge=%v", edges[0])
	}
}

func TestRouterInspectRunGraphTruncatesPromptUnlessSingleNode(t *testing.T) {
	graph := twoAgentGraph()
	long := ""
	for i := 0; i < 200; i++ {
		long += "长"
	}
	graph.Nodes[0].Params["prompt"] = long
	store, _, run, _ := newWorkflowCommentFixture(t, "task-inspect-trunc", "run-inspect-trunc", graph)
	env := patchRunToolEnv(t, store, run.TaskID)
	payload := inspectRunGraphPayload(t, env, `{"include_prompt":true}`)
	nodes, _ := payload["nodes"].([]any)
	prompt, _ := nodes[0].(map[string]any)["prompt"].(string)
	if len([]rune(prompt)) > routerInspectGraphPromptCap+1 {
		t.Fatalf("prompt not truncated: %d runes", len([]rune(prompt)))
	}
	detail := inspectRunGraphPayload(t, env, `{"node_id":"execute","include_prompt":true}`)
	node := detail["nodes"].([]any)[0].(map[string]any)
	if node["prompt"] != long {
		t.Fatalf("single-node prompt was truncated")
	}
}
