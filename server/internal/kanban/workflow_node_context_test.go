package kanban

import (
	"context"
	"strings"
	"testing"
)

// contextFixture 构造一个带指定图与上游产出的执行现场。Returned node 是
// nodeID 对应的定义，runflowNode 用标准 attempt 键。上游产出直接放在
// run.NodeOutputs 投影里，模拟正常收尾后的结构化输出。
func contextFixture(t *testing.T, taskID, runID string, nodes []WorkflowNode, edges []WorkflowEdge, nodeID string, outputs map[string]map[string]any) (*TaskStore, *Service, *Runflow, WorkflowNode, RunflowNode) {
	t.Helper()
	store, svc, run, _ := newWorkflowAttemptFixture(t, taskID, runID)
	run.Graph = WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}, Nodes: nodes, Edges: edges}
	run.NodeOutputs = outputs
	var node WorkflowNode
	for _, n := range nodes {
		if n.ID == nodeID {
			node = n
		}
	}
	if node.ID == "" {
		t.Fatalf("fixture graph missing node %q", nodeID)
	}
	runflowNode := RunflowNode{ID: "nr-" + nodeID + "-1", RunID: runID, NodeID: nodeID, Iteration: 1, Attempt: 1, Status: RunflowNodeQueued}
	return store, svc, run, node, runflowNode
}

func prepareContextPrompt(t *testing.T, store *TaskStore, svc *Service, run *Runflow, node WorkflowNode, runflowNode RunflowNode) string {
	t.Helper()
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	exec, err := svc.PrepareWorkflowNode(context.Background(), store, run, node, runflowNode)
	if err != nil {
		t.Fatalf("PrepareWorkflowNode: %v", err)
	}
	return exec.Prompt
}

// 没有任何 context_in 时，节点默认拿到所有直接上游的简化输出（summary）。
// prompt 里不再写 {previous_output}，上下文由运行时注入。
func TestWorkflowNodeContextDefaultsToDirectUpstreamSummary(t *testing.T) {
	plan := WorkflowNode{ID: "plan", Name: "设计", Kind: NodeKindAgent, Params: map[string]any{"prompt": "出方案"}}
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "照着做"}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-default-task", "ctx-default-run",
		[]WorkflowNode{plan, build}, []WorkflowEdge{{From: "plan", To: "build"}}, "build",
		map[string]map[string]any{"plan": {"summary": "SUMMARY_PLAN", "data": map[string]any{"secret": "SECRET_TOKEN"}}})
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if !strings.Contains(prompt, "SUMMARY_PLAN") {
		t.Fatalf("prompt = %q, want default direct upstream summary injected", prompt)
	}
	if strings.Contains(prompt, "SECRET_TOKEN") {
		t.Fatalf("prompt = %q, default context must only carry the simplified summary", prompt)
	}
}

// 声明 context_in 时按 from + select 选结构化字段；未选中的字段不注入。
func TestWorkflowNodeContextInSelectsStructuredFields(t *testing.T) {
	plan := WorkflowNode{ID: "plan", Name: "设计", Kind: NodeKindAgent, Params: map[string]any{"prompt": "出方案"}}
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "照着做",
		"context_in": []any{
			map[string]any{"from": "plan", "select": []any{"summary", "data.files"}},
		},
	}}
	outputs := map[string]map[string]any{"plan": {
		"summary": "SUMMARY_PLAN",
		"data":    map[string]any{"files": []any{"FILE_A.go"}, "secret": "SECRET_TOKEN"},
	}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-select-task", "ctx-select-run",
		[]WorkflowNode{plan, build}, []WorkflowEdge{{From: "plan", To: "build"}}, "build", outputs)
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	for _, want := range []string{"SUMMARY_PLAN", "FILE_A.go"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt = %q, want selected field %q injected", prompt, want)
		}
	}
	if strings.Contains(prompt, "SECRET_TOKEN") {
		t.Fatalf("prompt = %q, unselected field must not be injected", prompt)
	}
}

// 选中的字段不存在时跳过，不报错、不重跑。
func TestWorkflowNodeContextInSkipsMissingSelectField(t *testing.T) {
	plan := WorkflowNode{ID: "plan", Name: "设计", Kind: NodeKindAgent, Params: map[string]any{"prompt": "出方案"}}
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":     "照着做",
		"context_in": map[string]any{"from": "plan", "select": []any{"summary", "data.missing"}},
	}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-skip-task", "ctx-skip-run",
		[]WorkflowNode{plan, build}, []WorkflowEdge{{From: "plan", To: "build"}}, "build",
		map[string]map[string]any{"plan": {"summary": "SUMMARY_PLAN", "data": map[string]any{"files": []any{"FILE_A.go"}}}})
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if !strings.Contains(prompt, "SUMMARY_PLAN") {
		t.Fatalf("prompt = %q, want existing field injected", prompt)
	}
	if strings.Contains(prompt, "data.missing") {
		t.Fatalf("prompt = %q, missing select field must be skipped silently", prompt)
	}
}

// 显式 select 选中的大字段与默认 summary 一样走字节截断：超过单个上游上限时
// 截断并以省略号结尾，不能把整段大字段原样注入下游 prompt。
func TestWorkflowNodeContextInTruncatesOversizedSelectedField(t *testing.T) {
	huge := strings.Repeat("A", workflowContextPerParentLimit+2000) + "TAIL_MARKER"
	plan := WorkflowNode{ID: "plan", Name: "设计", Kind: NodeKindAgent, Params: map[string]any{"prompt": "出方案"}}
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":     "照着做",
		"context_in": map[string]any{"from": "plan", "select": []any{"summary"}},
	}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-trunc-task", "ctx-trunc-run",
		[]WorkflowNode{plan, build}, []WorkflowEdge{{From: "plan", To: "build"}}, "build",
		map[string]map[string]any{"plan": {"summary": huge}})
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if strings.Contains(prompt, huge) {
		t.Fatalf("prompt injected the oversized selected field verbatim, want byte truncation")
	}
	if !strings.Contains(prompt, "…") {
		t.Fatalf("prompt = %q, want truncation ellipsis for oversized selected field", prompt)
	}
	if strings.Contains(prompt, "TAIL_MARKER") {
		t.Fatalf("prompt = %q, content past the per-parent byte limit must be dropped", prompt)
	}
}

// 多个上游的选中字段共享总字节预算：累计超限时后续内容按剩余预算截断，
// 不让总注入量突破总量上限。
func TestWorkflowNodeContextInRespectsTotalByteBudget(t *testing.T) {
	perNode := workflowContextPerParentLimit - 2000
	aText := strings.Repeat("A", perNode)
	bText := strings.Repeat("B", perNode)
	cText := strings.Repeat("C", perNode) + "TAIL_C_MARKER"
	a := WorkflowNode{ID: "a", Name: "A", Kind: NodeKindAgent, Params: map[string]any{"prompt": "a"}}
	b := WorkflowNode{ID: "b", Name: "B", Kind: NodeKindAgent, Params: map[string]any{"prompt": "b"}}
	c := WorkflowNode{ID: "c", Name: "C", Kind: NodeKindAgent, Params: map[string]any{"prompt": "c"}}
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "收",
		"context_in": []any{
			map[string]any{"from": "a", "select": []any{"summary"}},
			map[string]any{"from": "b", "select": []any{"summary"}},
			map[string]any{"from": "c", "select": []any{"summary"}},
		},
	}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-total-task", "ctx-total-run",
		[]WorkflowNode{a, b, c, build}, nil, "build",
		map[string]map[string]any{
			"a": {"summary": aText},
			"b": {"summary": bText},
			"c": {"summary": cText},
		})
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	for _, want := range []string{aText, bText} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing an in-budget upstream field %q", want[:8])
		}
	}
	if strings.Contains(prompt, "TAIL_C_MARKER") {
		t.Fatalf("prompt = %q, third upstream must be cut once the total byte budget is spent", prompt)
	}
	if !strings.Contains(prompt, "…") {
		t.Fatalf("prompt = %q, want ellipsis where the total budget cut the later upstream", prompt)
	}
}

// context_in 指向一个没有产出的上游时给简短提示，不报错。
func TestWorkflowNodeContextInMissingUpstreamDegrades(t *testing.T) {
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":     "照着做",
		"context_in": []any{map[string]any{"from": "ghost", "select": []any{"summary"}}},
	}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-missing-task", "ctx-missing-run",
		[]WorkflowNode{build}, nil, "build", nil)
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if !strings.Contains(prompt, "ghost") || !strings.Contains(prompt, "暂无产出") {
		t.Fatalf("prompt = %q, want a short missing-upstream hint for ghost", prompt)
	}
}

// context_in 结构不合法时宽松降级到默认直接上游摘要，不报错。
func TestWorkflowNodeContextInMalformedDegradesToDefault(t *testing.T) {
	plan := WorkflowNode{ID: "plan", Name: "设计", Kind: NodeKindAgent, Params: map[string]any{"prompt": "出方案"}}
	build := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":     "照着做",
		"context_in": 42,
	}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-malformed-task", "ctx-malformed-run",
		[]WorkflowNode{plan, build}, []WorkflowEdge{{From: "plan", To: "build"}}, "build",
		map[string]map[string]any{"plan": {"summary": "SUMMARY_PLAN"}})
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if !strings.Contains(prompt, "SUMMARY_PLAN") {
		t.Fatalf("prompt = %q, malformed context_in must degrade to default upstream summary", prompt)
	}
}

// 起始节点没有上游：没有 context_in 时 prompt 原样通过，不报错。
func TestWorkflowNodeContextStartNodeSucceeds(t *testing.T) {
	start := WorkflowNode{ID: "start", Kind: NodeKindAgent, Params: map[string]any{"prompt": "开始干活"}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-start-task", "ctx-start-run",
		[]WorkflowNode{start}, nil, "start", nil)
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if prompt != "开始干活" {
		t.Fatalf("prompt = %q, want untouched start-node prompt", prompt)
	}
}

// previous_output 不再是运行时占位符：起始节点写了它也不会 fail closed，
// 而是按字面量留下（离线迁移负责清除历史 prompt 里的它）。
func TestWorkflowNodePreviousOutputPlaceholderIsNotRecognized(t *testing.T) {
	if containsString(WorkflowPromptPlaceholders, "previous_output") {
		t.Fatalf("WorkflowPromptPlaceholders still contains previous_output: %v", WorkflowPromptPlaceholders)
	}
	start := WorkflowNode{ID: "start", Kind: NodeKindAgent, Params: map[string]any{"prompt": "继续 {previous_output}"}}
	store, svc, run, node, runflowNode := contextFixture(t, "ctx-legacy-task", "ctx-legacy-run",
		[]WorkflowNode{start}, nil, "start", nil)
	prompt := prepareContextPrompt(t, store, svc, run, node, runflowNode)
	if prompt != "继续 {previous_output}" {
		t.Fatalf("prompt = %q, want the literal left as-is without a fail-closed placeholder", prompt)
	}
}

// 作者态校验把旧的 {previous_output} 挡在新图之外，并提示改用 context_in。
func TestWorkflowAuthoringRejectsRemovedPreviousOutputPlaceholder(t *testing.T) {
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "设计"}},
		{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "按照方案实现：{previous_output}"}},
	}, Edges: []WorkflowEdge{{From: "a", To: "b"}}}
	err := ValidateWorkflowDefinitionForAuthoring(graph)
	if err == nil || !strings.Contains(err.Error(), "previous_output") || !strings.Contains(err.Error(), "context_in") {
		t.Fatalf("err = %v, want a removed-placeholder error pointing at context_in", err)
	}
}

// Agent 节点默认独立会话（new_session），不再默认共用整轮 Run 的一条会话。
func TestWorkflowNodeSessionStrategyDefaultsToNewSession(t *testing.T) {
	node := WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: map[string]any{}}
	got, _, err := WorkflowNodeSessionStrategy(node)
	if err != nil {
		t.Fatalf("WorkflowNodeSessionStrategy: %v", err)
	}
	if got != SessionStrategyNew {
		t.Fatalf("default session strategy = %q, want %q", got, SessionStrategyNew)
	}
}

// 写节点不再被调度层整体排除：并行批可以包含写节点，由运行时 workspace 锁
// 串行化同 workspace、放行不同独立 worktree。
func TestParallelReadyNodesBatchesWriterNodesForRuntimeLock(t *testing.T) {
	writerA := WorkflowNode{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "写 A"}}
	writerB := WorkflowNode{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "写 B"}}
	nodes, edges := forkGraph(writerA, writerB)
	_, svc, run := parallelBranchFixture(t, "ctx-par-writer-task", "ctx-par-writer-run", nodes, edges)
	svc.SetParallelBranches(true)
	batch := svc.parallelReadyNodes(run, []string{"a", "b"})
	if len(batch) != 2 {
		t.Fatalf("batch = %v, writer nodes must be admitted for runtime workspace locking", batch)
	}
}

// 混合了条件/人工门的非 Agent 前沿仍然串行推进。
func TestParallelReadyNodesKeepsNonAgentFrontSerial(t *testing.T) {
	writerA := WorkflowNode{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "写 A"}}
	gate := WorkflowNode{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认"}}
	nodes, edges := forkGraph(writerA, gate)
	_, svc, run := parallelBranchFixture(t, "ctx-par-gate-task", "ctx-par-gate-run", nodes, edges)
	svc.SetParallelBranches(true)
	if batch := svc.parallelReadyNodes(run, []string{"a", "gate"}); len(batch) != 0 {
		t.Fatalf("batch = %v, a frontier containing a non-agent node must stay serial", batch)
	}
}
