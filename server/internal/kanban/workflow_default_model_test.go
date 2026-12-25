package kanban

import (
	"context"
	"fmt"
	"testing"
)

// W3 T4：模型档三层 —— 节点 `params.model` > workflow `defaults.model` > 常规 Worker
// 默认。中间这一档就是「按任务选模型」：任务选哪个 workflow，就继承它的默认模型；
// 单个节点想换再自己覆盖。用户裁定「按任务选模型……可以融入到 workflow 里」，所以
// 这里没有单独的 Task.Model 列。
func TestWorkflowAgentProfileNodeModelWinsOverDefaults(t *testing.T) {
	def := WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}}
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"model": "opus"}}
	if got := def.AgentProfileFor(node).Model; got != "opus" {
		t.Fatalf("model = %q, want the node param to win", got)
	}
}

// 显式 default 必须压过 workflow 固定默认：它表示交给 harness 自动选，
// 不是继承 defaults.model。
func TestWorkflowAgentProfileExplicitDefaultOverridesWorkflowDefault(t *testing.T) {
	def := WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}}
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"model": "default"}}
	if got := def.AgentProfileFor(node).Model; got != workflowModelDefault {
		t.Fatalf("model = %q, want the explicit harness default to win", got)
	}
}

// 大小写与空白变体统一成同一个哨兵，避免 UI 传出 "Default" 时被当成未知模型。
func TestWorkflowAgentProfileNormalizesDefaultSentinel(t *testing.T) {
	def := WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}}
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"model": " Default "}}
	if got := def.AgentProfileFor(node).Model; got != workflowModelDefault {
		t.Fatalf("model = %q, want %q", got, workflowModelDefault)
	}
}

func TestWorkflowAgentProfileFallsBackToWorkflowDefault(t *testing.T) {
	def := WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}}
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现"}}
	if got := def.AgentProfileFor(node).Model; got != "sonnet" {
		t.Fatalf("model = %q, want the workflow default", got)
	}
}

// 内置 Worker 的缺省档只在节点和图都没有指定模型时生效。
func TestWorkflowAgentProfileDefaultsToHaikuWhenNoTierSetsAModel(t *testing.T) {
	def := WorkflowDefinition{}
	if got := def.AgentProfileFor(WorkflowNode{ID: "build", Kind: NodeKindAgent}).Model; got != "haiku" {
		t.Fatalf("model = %q, want haiku", got)
	}
}

func TestWorkflowAgentProfileTrimsDefaultModel(t *testing.T) {
	def := WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "  sonnet  "}}
	if got := def.AgentProfileFor(WorkflowNode{ID: "build"}).Model; got != "sonnet" {
		t.Fatalf("model = %q, want the trimmed default", got)
	}
}

// 生产路径：PrepareWorkflowNode 把解析结果放进 exec.Profile，适配层直接读它，
// 不再自己重新拼一遍 —— 否则层级只在单元层面正确、真正跑起来还是旧行为。
func TestPrepareWorkflowNodeAppliesWorkflowDefaultModel(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-model-task", "wf-model-run")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	run.Graph.Defaults = &WorkflowDefaults{Model: "sonnet"}

	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现"}}
	exec, err := svc.PrepareWorkflowNode(ctx, store, run, node, attemptRunflowNode(run.ID))
	if err != nil {
		t.Fatalf("PrepareWorkflowNode: %v", err)
	}
	if exec.Profile.Model != "sonnet" {
		t.Fatalf("exec profile model = %q, want the workflow default", exec.Profile.Model)
	}
}

func TestPrepareWorkflowNodeKeepsNodeModelOverWorkflowDefault(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-model-task-2", "wf-model-run-2")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	run.Graph.Defaults = &WorkflowDefaults{Model: "sonnet"}

	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "实现",
		"model":  "opus",
	}}
	exec, err := svc.PrepareWorkflowNode(ctx, store, run, node, attemptRunflowNode(run.ID))
	if err != nil {
		t.Fatalf("PrepareWorkflowNode: %v", err)
	}
	if exec.Profile.Model != "opus" {
		t.Fatalf("exec profile model = %q, want the node param", exec.Profile.Model)
	}
}

func TestPrepareWorkflowNodesAllowDifferentProfilesInOneRun(t *testing.T) {
	ctx := context.Background()
	store, svc, run, first := newWorkflowAttemptFixture(t, "wf-profile-mix-task", "wf-profile-mix-run")
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	second := WorkflowNode{ID: "review", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "审查", "agent": "codex", "model": "opus",
	}}
	first.Params["agent"] = "claude"
	first.Params["model"] = "sonnet"
	run.Graph.Nodes = []WorkflowNode{first, second}
	for i, node := range run.Graph.Nodes {
		nr := attemptRunflowNode(run.ID)
		nr.ID = fmt.Sprintf("nr-%s-1", node.ID)
		nr.NodeID = node.ID
		exec, err := svc.PrepareWorkflowNode(ctx, store, run, node, nr)
		if err != nil {
			t.Fatalf("PrepareWorkflowNode(%s): %v", node.ID, err)
		}
		wantAgent, wantModel := "claude", "sonnet"
		if i == 1 {
			wantAgent, wantModel = "codex", "opus"
		}
		if exec.Profile.Agent != wantAgent || exec.Profile.Model != wantModel {
			t.Fatalf("node %q profile = %+v, want %s/%s", node.ID, exec.Profile, wantAgent, wantModel)
		}
	}
}

// RunflowNode 行是运行视图与 Router inspect_run 的事实来源：继承来的默认模型也要
// 落在行上。否则跑的是 sonnet，界面与 Router 看到的却是「这个节点没设模型」。
func TestRunWorkflowNodeAttemptRecordsInheritedDefaultModel(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-model-record-task", "wf-model-record-run")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	run.Graph.Defaults = &WorkflowDefaults{Model: "sonnet"}

	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	final, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if final.Model != "sonnet" {
		t.Fatalf("node run model = %q, want the inherited workflow default", final.Model)
	}
}

// 节点自己的 params.model 仍然优先于 workflow 默认：落行的是「实际会跑的档」。
func TestRunWorkflowNodeAttemptKeepsNodeModelOnTheRow(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-model-row-task", "wf-model-row-run")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	run.Graph.Defaults = &WorkflowDefaults{Model: "sonnet"}
	node.Params["model"] = "opus"
	run.Graph.Nodes = []WorkflowNode{node}

	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	final, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if final.Model != "opus" {
		t.Fatalf("node run model = %q, want the node param", final.Model)
	}
}

// 显式 default 表示「交给 harness 自动选」：既不被 workflow 默认覆盖，
// 落行也保留哨兵，运行视图与 Router 看到的是同一个决定。
func TestRunWorkflowNodeAttemptRecordsExplicitDefaultSentinel(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-model-sentinel-task", "wf-model-sentinel-run")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	run.Graph.Defaults = &WorkflowDefaults{Model: "sonnet"}
	node.Params["model"] = "default"
	run.Graph.Nodes = []WorkflowNode{node}

	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	final, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if final.Model != workflowModelDefault {
		t.Fatalf("node run model = %q, want %q", final.Model, workflowModelDefault)
	}
}

func TestWorkerDispatchRecordsRoutineModel(t *testing.T) {
	ctx := context.Background()
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现"}}
	graph := WorkflowDefinition{Defaults: &WorkflowDefaults{}, Nodes: []WorkflowNode{node}}
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-model-none-task", "wf-model-none-run", graph)
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err != nil {
		t.Fatal(err)
	}
	row, err := store.RunflowNodeByKey(ctx, run.ID, node.ID, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.execs) != 1 || runner.execs[0].Profile.Model != "haiku" || row.Model != "haiku" {
		t.Fatalf("executions = %d, persisted model = %q, want one haiku attempt", len(runner.execs), row.Model)
	}
}

// Router 运行期 set_node_model 同样接受 default：落进图参数的是哨兵，下一次
// attempt 按 harness 自动默认执行，而不是被旧 guard 拒绝。
func TestSetWorkflowNodeModelForRouterAcceptsHarnessDefault(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-model-default", "run-model-default", twoAgentGraph())
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	if _, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "上游 502"); err != nil {
		t.Fatalf("MarkRunflowNodeRecoveryPending: %v", err)
	}
	if err := svc.SetWorkflowNodeModelForRouter(ctx, root.ID, run.TaskID, "execute", "default", "交给 harness"); err != nil {
		t.Fatalf("SetWorkflowNodeModelForRouter(default): %v", err)
	}
	fresh, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	node, ok := fresh.Graph.node("execute")
	if !ok {
		t.Fatal("execute node missing")
	}
	if model, _ := node.Params["model"].(string); model != workflowModelDefault {
		t.Fatalf("model param = %q, want %q", model, workflowModelDefault)
	}
}

// Router 起草的图是模型写的：默认模型要规整成可执行的形状 —— 去空白，空串
// 就当没设（否则会在运行期变成一个假的空模型档）。
func TestSanitizeRouterGraphNormalizesDefaultModel(t *testing.T) {
	graph, err := sanitizeRouterGraph(&WorkflowDefinition{
		Nodes:    []WorkflowNode{{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "做"}}},
		Defaults: &WorkflowDefaults{Model: "  sonnet  "},
	})
	if err != nil {
		t.Fatalf("sanitizeRouterGraph: %v", err)
	}
	if graph.Defaults == nil || graph.Defaults.Model != "sonnet" {
		t.Fatalf("defaults = %+v, want trimmed model", graph.Defaults)
	}
}

func TestSanitizeRouterGraphDropsEmptyDefaultModel(t *testing.T) {
	graph, err := sanitizeRouterGraph(&WorkflowDefinition{
		Nodes:    []WorkflowNode{{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "做"}}},
		Defaults: &WorkflowDefaults{Model: "   "},
	})
	if err != nil {
		t.Fatalf("sanitizeRouterGraph: %v", err)
	}
	if graph.Defaults != nil {
		t.Fatalf("defaults = %+v, want nil for an empty model", graph.Defaults)
	}
}
