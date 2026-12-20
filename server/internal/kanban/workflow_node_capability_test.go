package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func capabilityNode(params map[string]any) WorkflowNode {
	return WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: params}
}

func TestWorkflowNodeRequiredCapabilitiesParsesAndNormalizes(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
		want   []string
	}{
		{"none", nil, nil},
		{"slice of any", map[string]any{"requires": []any{" MCP ", "cancel", "cancel"}}, []string{"cancel", "mcp"}},
		{"slice of string", map[string]any{"requires": []string{"session_resume", "streaming"}}, []string{"session_resume", "streaming"}},
		{"comma string", map[string]any{"requires": "cancel, streaming ,mcp"}, []string{"cancel", "mcp", "streaming"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := WorkflowNodeRequiredCapabilities(capabilityNode(tc.params))
			if err != nil {
				t.Fatalf("required capabilities: %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("required capabilities = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWorkflowNodeRequiredCapabilitiesRejectsUnknownName(t *testing.T) {
	_, err := WorkflowNodeRequiredCapabilities(capabilityNode(map[string]any{"requires": []any{"teleport"}}))
	if err == nil {
		t.Fatal("unknown capability must fail closed")
	}
	if !strings.Contains(err.Error(), "teleport") {
		t.Fatalf("error = %v, want it to name the unknown capability", err)
	}
}

func TestResolveWorkflowNodeConnectorKeepsCompatiblePreferred(t *testing.T) {
	profile := WorkflowNodeAgentProfile{Agent: "claude", Model: "opus"}
	node := capabilityNode(map[string]any{"requires": []any{"cancel", "streaming", "mcp"}})

	got, basis, err := ResolveWorkflowNodeConnector(profile, node)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.Agent != "claude" || got.Model != "opus" {
		t.Fatalf("resolved profile = %#v, want the requested claude profile unchanged", got)
	}
	var frozen workflowConnectorCapabilityBasis
	if err := json.Unmarshal([]byte(basis), &frozen); err != nil {
		t.Fatalf("basis is not JSON: %v (%q)", err, basis)
	}
	if frozen.Connector != "claude" || frozen.Fallback {
		t.Fatalf("basis = %#v, want connector=claude without fallback", frozen)
	}
	if strings.Join(frozen.Required, ",") != "cancel,mcp,streaming" {
		t.Fatalf("basis required = %v", frozen.Required)
	}
	for _, capability := range []string{"cancel", "mcp", "streaming"} {
		if strings.TrimSpace(frozen.Evidence[capability]) == "" {
			t.Fatalf("basis has no evidence for %q: %#v", capability, frozen.Evidence)
		}
	}
}

func TestResolveWorkflowNodeConnectorDeterministicFallback(t *testing.T) {
	// claude 仓内证据不支持无人值守；codex 支持。首选 claude 时必须确定性地回退。
	profile := WorkflowNodeAgentProfile{Agent: "claude", Model: "opus", Mode: "default"}
	node := capabilityNode(map[string]any{"requires": []any{"unattended"}})

	first, basis, err := ResolveWorkflowNodeConnector(profile, node)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	second, basisAgain, err := ResolveWorkflowNodeConnector(profile, node)
	if err != nil {
		t.Fatalf("resolve again: %v", err)
	}
	if first.Agent != "codex" {
		t.Fatalf("resolved profile = %#v, want codex fallback", first)
	}
	if first.Model != "" {
		t.Fatalf("resolved profile = %#v, want fallback to drop the harness-bound model", first)
	}
	if first.Mode != "default" {
		t.Fatalf("resolved profile = %#v, want the graph-level mode preserved across fallback", first)
	}
	if first != second || basis != basisAgain {
		t.Fatalf("resolution is not deterministic: %#v/%q vs %#v/%q", first, basis, second, basisAgain)
	}
	var frozen workflowConnectorCapabilityBasis
	if err := json.Unmarshal([]byte(basis), &frozen); err != nil {
		t.Fatalf("basis is not JSON: %v (%q)", err, basis)
	}
	if frozen.Connector != "codex" || !frozen.Fallback || frozen.Preferred != "claude" {
		t.Fatalf("basis = %#v, want preferred=claude connector=codex fallback", frozen)
	}
}

// TestWorkflowNodeCapabilityFallbackOnlyClaimsModelDropped pins the audit basis to what
// actually executes. The executor persists only Agent/Model on the RunflowNode
// and workflowFrozenNodeProfile reapplies the graph's mode/effort/fast_service/
// plan_mode. So connector fallback drops the harness-bound model, but the four
// graph-level knobs keep applying and must not be reported as dropped.
func TestWorkflowNodeCapabilityFallbackOnlyClaimsModelDropped(t *testing.T) {
	unattended := capabilityNode(map[string]any{"requires": []any{"unattended"}})

	t.Run("graph knobs without a model survive fallback and nothing is dropped", func(t *testing.T) {
		profile := WorkflowNodeAgentProfile{
			Agent: "claude",
			Mode:  "plan", Effort: "high", FastService: "fast", PlanMode: true,
		}
		got, basis, err := ResolveWorkflowNodeConnector(profile, unattended)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if got.Agent != "codex" {
			t.Fatalf("resolved connector = %#v, want codex fallback", got)
		}
		if got.Mode != "plan" || got.Effort != "high" || got.FastService != "fast" || !got.PlanMode {
			t.Fatalf("resolved knobs = %#v, want graph-level mode/effort/fast_service/plan_mode preserved", got)
		}
		var frozen workflowConnectorCapabilityBasis
		if err := json.Unmarshal([]byte(basis), &frozen); err != nil {
			t.Fatalf("basis is not JSON: %v (%q)", err, basis)
		}
		if frozen.DroppedKnobs {
			t.Fatalf("basis = %#v, want no dropped knobs: only the model is harness-bound and no model was set", frozen)
		}
	})

	t.Run("fallback drops the model but keeps graph knobs through execution", func(t *testing.T) {
		ctx := context.Background()
		store, svc, run, node := newWorkflowAttemptFixture(t, "wf-knobs-task", "wf-knobs-run")
		node.Params["agent"] = "claude"
		node.Params["model"] = "opus"
		node.Params["mode"] = "plan"
		node.Params["effort"] = "high"
		node.Params["fast_service"] = "fast"
		node.Params["plan_mode"] = true
		node.Params["requires"] = []any{"unattended"}
		runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{
			{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}},
		}}
		svc.SetWorkflowNodeRunner(runner)

		got, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID))
		if err != nil {
			t.Fatalf("RunWorkflowNodeAttempt: %v", err)
		}
		if got.Model != "" {
			t.Fatalf("persisted model = %q, want the harness-bound model dropped on fallback", got.Model)
		}
		if len(runner.execs) != 1 {
			t.Fatalf("runner execs = %d, want 1", len(runner.execs))
		}
		exec := runner.execs[0].Profile
		if exec.Agent != "codex" || exec.Model != "" {
			t.Fatalf("executed profile = %#v, want frozen codex fallback without the claude model", exec)
		}
		if exec.Mode != "plan" || exec.Effort != "high" || exec.FastService != "fast" || !exec.PlanMode {
			t.Fatalf("executed profile knobs = %#v, want graph-level mode/effort/fast_service/plan_mode preserved", exec)
		}
		var frozen workflowConnectorCapabilityBasis
		if err := json.Unmarshal([]byte(got.CapabilityBasis), &frozen); err != nil {
			t.Fatalf("basis is not JSON: %v (%q)", err, got.CapabilityBasis)
		}
		if !frozen.DroppedKnobs || !frozen.Fallback {
			t.Fatalf("basis = %#v, want fallback with the model recorded as dropped", frozen)
		}
	})
}

func TestResolveWorkflowNodeConnectorFailsClosedWhenNothingCompatible(t *testing.T) {
	// 仓内对两个 canonical connector 都没有附件能力证据：不得假设，必须失败。
	profile := WorkflowNodeAgentProfile{Agent: "claude"}
	node := capabilityNode(map[string]any{"requires": []any{"attachments"}})

	got, basis, err := ResolveWorkflowNodeConnector(profile, node)
	if err == nil {
		t.Fatalf("resolve succeeded (%#v / %q), want fail closed", got, basis)
	}
	if !strings.Contains(err.Error(), "attachments") {
		t.Fatalf("error = %v, want it to name the missing capability", err)
	}
	if !strings.Contains(err.Error(), "claude") || !strings.Contains(err.Error(), "codex") {
		t.Fatalf("error = %v, want it to list the incompatible connectors", err)
	}
}

func TestResolveWorkflowNodeConnectorNoRequirementsKeepsProfile(t *testing.T) {
	profile := WorkflowNodeAgentProfile{Agent: "codex", Model: "gpt-5-codex", Mode: "full"}
	got, basis, err := ResolveWorkflowNodeConnector(profile, capabilityNode(nil))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != profile {
		t.Fatalf("resolved profile = %#v, want untouched %#v", got, profile)
	}
	var frozen workflowConnectorCapabilityBasis
	if err := json.Unmarshal([]byte(basis), &frozen); err != nil {
		t.Fatalf("basis is not JSON: %v (%q)", err, basis)
	}
	if len(frozen.Required) != 0 || frozen.Connector != "codex" || frozen.Fallback {
		t.Fatalf("basis = %#v, want none-required freeze of the requested connector", frozen)
	}
}

func TestResolveWorkflowNodeConnectorEmptyPreferredUsesCanonicalOrder(t *testing.T) {
	// 没有指定 Connector 时按静态表的 canonical 顺序选：claude 在前。
	node := capabilityNode(map[string]any{"requires": []any{"streaming"}})
	got, _, err := ResolveWorkflowNodeConnector(WorkflowNodeAgentProfile{}, node)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.Agent != "claude" {
		t.Fatalf("resolved profile = %#v, want canonical first connector claude", got)
	}
}

func TestResolveWorkflowNodeConnectorDifferentNodesDifferentCombos(t *testing.T) {
	streaming, _, err := ResolveWorkflowNodeConnector(WorkflowNodeAgentProfile{Agent: "claude"},
		capabilityNode(map[string]any{"requires": []any{"streaming"}}))
	if err != nil {
		t.Fatalf("streaming node: %v", err)
	}
	unattended, _, err := ResolveWorkflowNodeConnector(WorkflowNodeAgentProfile{Agent: "claude"},
		capabilityNode(map[string]any{"requires": []any{"unattended"}}))
	if err != nil {
		t.Fatalf("unattended node: %v", err)
	}
	if streaming.Agent != "claude" || unattended.Agent != "codex" {
		t.Fatalf("combos = %q/%q, want streaming=claude unattended=codex", streaming.Agent, unattended.Agent)
	}
}

func TestWorkflowNodeAttemptFreezesFallbackConnectorInTrajectory(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-cap-task", "wf-cap-run")
	node.Params["agent"] = "claude"
	node.Params["model"] = "opus"
	node.Params["requires"] = []any{"unattended"}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}}}
	svc.SetWorkflowNodeRunner(runner)

	got, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID))
	if err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	if len(runner.execs) != 1 {
		t.Fatalf("runner execs = %d, want 1", len(runner.execs))
	}
	if exec := runner.execs[0]; exec.Profile.Agent != "codex" || exec.Profile.Model != "" {
		t.Fatalf("executed profile = %#v, want frozen codex fallback without the claude model", exec.Profile)
	}
	if got.Agent != "codex" || strings.TrimSpace(got.CapabilityBasis) == "" {
		t.Fatalf("persisted node run = %#v, want frozen codex connector and capability basis", got)
	}
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	var started *RunflowEvent
	for i := range events {
		if events[i].Type == WorkflowEventNodeStarted {
			started = &events[i]
		}
	}
	if started == nil {
		t.Fatal("no node_started event")
	}
	if started.Payload["agent"] != "codex" || started.Payload["capability_basis"] != got.CapabilityBasis {
		t.Fatalf("node_started payload = %#v, want frozen agent/basis", started.Payload)
	}
}

func TestWorkflowNodeAttemptRetryKeepsFrozenConnector(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-freeze-task", "wf-freeze-run")
	node.Params["agent"] = "claude"
	node.Params["requires"] = []any{"unattended"}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{
		{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "first"}},
		{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "retry"}},
	}}
	svc.SetWorkflowNodeRunner(runner)

	first, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID))
	if err != nil {
		t.Fatalf("first attempt: %v", err)
	}
	if first.Agent != "codex" {
		t.Fatalf("first attempt agent = %q, want codex", first.Agent)
	}
	retry, _, err := store.CreateRetryRunflowNode(ctx, run, first)
	if err != nil {
		t.Fatalf("CreateRetryRunflowNode: %v", err)
	}
	if retry.Agent != "codex" || retry.CapabilityBasis != first.CapabilityBasis {
		t.Fatalf("retry row = %#v, want the frozen connector and basis copied", retry)
	}
	// 即使节点配置改成只有 claude 满足的能力，已冻结的重试也不得改跑另一个 Connector。
	node.Params["requires"] = []any{"mcp"}
	second, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, retry)
	if err != nil {
		t.Fatalf("retry attempt: %v", err)
	}
	if second.Agent != "codex" {
		t.Fatalf("retry agent = %q, want frozen codex", second.Agent)
	}
	if len(runner.execs) != 2 || runner.execs[1].Profile.Agent != "codex" {
		t.Fatalf("retry executed profile = %#v, want codex", runner.execs)
	}
}

func TestWorkflowNodeAttemptFailsClosedBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-closed-task", "wf-closed-run")
	node.Params["agent"] = "claude"
	node.Params["requires"] = []any{"attachments"}
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)

	_, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID))
	if err == nil {
		t.Fatal("attempt with no compatible connector must fail closed")
	}
	if !strings.Contains(err.Error(), "attachments") {
		t.Fatalf("error = %v, want the missing capability named", err)
	}
	if runner.ensureCalls != 0 || runner.runCalls != 0 {
		t.Fatalf("runner dispatched ensure=%d run=%d, want none", runner.ensureCalls, runner.runCalls)
	}
}

func TestWorkflowNodeAttemptCapabilityFailurePersistsTerminalRunflowNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-cap-fail-task", "wf-cap-fail-run")
	node.Params["agent"] = "claude"
	node.Params["requires"] = []any{"attachments"}
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)

	got, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID))
	if err == nil || !strings.Contains(err.Error(), "attachments") {
		t.Fatalf("RunWorkflowNodeAttempt err = %v, want missing attachments capability", err)
	}
	if got.Status != RunflowNodeFail || got.FinishedAt.IsZero() {
		t.Fatalf("node run = %#v, want failed terminal row", got)
	}
	if runner.ensureCalls != 0 || runner.runCalls != 0 {
		t.Fatalf("runner dispatched ensure=%d run=%d, want no session or turn", runner.ensureCalls, runner.runCalls)
	}
	if got.SessionKey != "" {
		t.Fatalf("node run session = %q, want none when capability resolution fails", got.SessionKey)
	}
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	if !hasWorkflowEvent(events, WorkflowEventNodeFailed, got.ID) {
		t.Fatalf("events = %#v, want node_failed for %s", events, got.ID)
	}
	if hasWorkflowEvent(events, WorkflowEventNodeStarted, got.ID) {
		t.Fatalf("events = %#v, capability failure must not emit node_started", events)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want waiting_user for a failed node without a live turn", task.Status)
	}
}

func hasWorkflowEvent(events []RunflowEvent, typ, runflowNodeID string) bool {
	for _, event := range events {
		if event.Type == typ && event.RunflowNodeID == runflowNodeID {
			return true
		}
	}
	return false
}

// 冻结行上的空 agent 不携带信息，无条件赋值却会把图上已经选定的 agent 抹回空 ——
// 节点起来就报 "agent required"（现场 #47 那一类）。model 的空值**是**有信息的：
// 换 Connector 时故意清掉绑定 harness 的模型，避免把 claude 的模型名发给 codex，
// 所以 model 保持无条件覆盖。
func TestFrozenNodeProfileKeepsGraphAgentWhenTheRowHasNone(t *testing.T) {
	basis, err := marshalWorkflowConnectorBasis(workflowConnectorCapabilityBasis{Connector: "claude"})
	if err != nil {
		t.Fatalf("marshal basis: %v", err)
	}
	profile := WorkflowNodeAgentProfile{Agent: "claude", Model: "sonnet", Mode: "plan"}

	got := workflowFrozenNodeProfile(profile, RunflowNode{Agent: "", Model: "sonnet", CapabilityBasis: basis})
	if got.Agent != "claude" {
		t.Fatalf("agent = %q, want the graph's claude（冻结行的空值不该抹掉它）", got.Agent)
	}
	if got.Model != "sonnet" || got.Mode != "plan" {
		t.Fatalf("profile = %+v, want model/mode untouched", got)
	}

	// 冻结行点名了别的 agent 就按行执行。
	got = workflowFrozenNodeProfile(profile, RunflowNode{Agent: "codex", Model: "sonnet", CapabilityBasis: basis})
	if got.Agent != "codex" {
		t.Fatalf("agent = %q, want the frozen codex", got.Agent)
	}

	// model 的空值是**故意的**（换 Connector 时清掉绑定 harness 的模型），必须保住。
	got = workflowFrozenNodeProfile(profile, RunflowNode{Agent: "codex", Model: "", CapabilityBasis: basis})
	if got.Model != "" {
		t.Fatalf("model = %q, want the deliberately dropped model to stay empty", got.Model)
	}
}
