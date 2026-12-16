package kanban

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/fs"
)

// This file pins the model source chain for retries and answered reruns:
// set_node_model edits the *current* Run graph, so a NEW attempt row must take
// its model from that graph. The connector (agent/harness) and its frozen
// CapabilityBasis are historical evidence and stay untouched.

func modelChainGraph() WorkflowDefinition {
	return WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{{
			ID:     "execute",
			Kind:   NodeKindAgent,
			Params: map[string]any{"prompt": "改代码", "agent": "claude"},
		}},
	}
}

func startFailedClaudeAttempt(t *testing.T, taskID, runID string) (*TaskStore, *Service, *WorkflowRun, fs.RootInfo, NodeRun) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, modelChainGraph())
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{errs: []error{errors.New("upstream down")}})
	node, ok := run.Graph.node("execute")
	if !ok {
		t.Fatal("execute node missing")
	}
	nr := NodeRun{
		ID: "nr-execute-1", RunID: run.ID, NodeID: "execute",
		Iteration: 0, Attempt: 1, Status: NodeRunQueued,
	}
	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, nr); err == nil {
		t.Fatal("RunWorkflowNodeAttempt: want the scripted failure")
	}
	failed, err := store.WorkflowNodeRunByKey(ctx, run.ID, "execute", "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	if failed.Status != NodeRunFail {
		t.Fatalf("first attempt status = %q, want fail", failed.Status)
	}
	if failed.Model != "sonnet" {
		t.Fatalf("first attempt model = %q, want sonnet from the workflow default", failed.Model)
	}
	if failed.CapabilityBasis == "" || failed.Agent == "" {
		t.Fatalf("first attempt frozen connector missing: %#v", failed)
	}
	return store, svc, run, root, failed
}

func TestRetryNodeRunModelDerivesFromCurrentRunGraph(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root, failed := startFailedClaudeAttempt(t, "wf-chain-retry-task", "wf-chain-retry-run")

	// Router writes the new model into the current Run graph; the next attempt
	// must execute with it instead of the value frozen on the failed row.
	if err := svc.SetWorkflowNodeModelForRouter(ctx, root.ID, run.TaskID, "execute", "opus", "换模型验链"); err != nil {
		t.Fatalf("SetWorkflowNodeModelForRouter: %v", err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	retried, _, err := store.CreateRetryWorkflowNodeRun(ctx, fresh, failed)
	if err != nil {
		t.Fatalf("CreateRetryWorkflowNodeRun: %v", err)
	}
	if retried.Model != "opus" {
		t.Fatalf("retry model = %q, want opus from the current Run graph", retried.Model)
	}
	if retried.Agent != failed.Agent || retried.Harness != failed.Harness || retried.CapabilityBasis != failed.CapabilityBasis {
		t.Fatalf("retry connector/basis = %#v, want frozen %#v", retried, failed)
	}
	if retried.PrevAttemptID != failed.ID {
		t.Fatalf("retry prev attempt = %q, want %q", retried.PrevAttemptID, failed.ID)
	}
	unchanged, err := store.WorkflowNodeRunByKey(ctx, run.ID, "execute", "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	if unchanged.Model != "sonnet" || unchanged.Status != NodeRunFail {
		t.Fatalf("historical attempt mutated: %#v", unchanged)
	}
}

func TestAnsweredNodeRunModelDerivesFromCurrentRunGraph(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root, failed := startFailedClaudeAttempt(t, "wf-chain-answer-task", "wf-chain-answer-run")
	failed.Input = map[string]any{"prompt": "改代码"}
	failed.SessionKey = "wf-attempt-session"

	if err := svc.SetWorkflowNodeModelForRouter(ctx, root.ID, run.TaskID, "execute", "haiku", "换模型验链"); err != nil {
		t.Fatalf("SetWorkflowNodeModelForRouter: %v", err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	answered, created, err := store.CreateAnsweredWorkflowNodeRun(ctx, fresh, failed, "按 A 方案", "activity-1")
	if err != nil {
		t.Fatalf("CreateAnsweredWorkflowNodeRun: %v", err)
	}
	if !created {
		t.Fatal("answered attempt was not created")
	}
	if answered.Model != "haiku" {
		t.Fatalf("answered model = %q, want haiku from the current Run graph", answered.Model)
	}
	if answered.Agent != failed.Agent || answered.Harness != failed.Harness || answered.CapabilityBasis != failed.CapabilityBasis {
		t.Fatalf("answered connector/basis = %#v, want frozen %#v", answered, failed)
	}
	if answered.SessionKey != failed.SessionKey {
		t.Fatalf("answered session = %q, want continuation %q", answered.SessionKey, failed.SessionKey)
	}
	if got, _ := answered.Input["user_answer"].(string); got != "按 A 方案" {
		t.Fatalf("answered input user_answer = %q", got)
	}
	unchanged, err := store.WorkflowNodeRunByKey(ctx, run.ID, "execute", "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	if unchanged.Model != "sonnet" || unchanged.Status != NodeRunFail {
		t.Fatalf("historical attempt mutated: %#v", unchanged)
	}
}

// waiting_user is the normal answer target: a node that stopped to ask the user
// is not a failed attempt, so the answered rerun must be pinned through the
// same chain. The new attempt takes the *current* Run graph model (set_node_model
// edits that graph after the waiting row was created) while keeping the frozen
// connector and its CapabilityBasis.
func TestAnsweredWaitingNodeRunModelDerivesFromCurrentRunGraph(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-chain-wait-task", "wf-chain-wait-run", modelChainGraph())
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{
		outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeBlocked, Reason: "需要用户选择方案"}},
	})
	node, ok := run.Graph.node("execute")
	if !ok {
		t.Fatal("execute node missing")
	}
	nr := NodeRun{
		ID: "nr-execute-1", RunID: run.ID, NodeID: "execute",
		Iteration: 0, Attempt: 1, Status: NodeRunQueued,
	}
	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, nr); err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	waiting, err := store.WorkflowNodeRunByKey(ctx, run.ID, "execute", "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	if waiting.Status != NodeRunWaitingUser {
		t.Fatalf("original status = %q, want waiting_user", waiting.Status)
	}
	if waiting.Model != "sonnet" || waiting.CapabilityBasis == "" {
		t.Fatalf("waiting row did not freeze connector/model: %#v", waiting)
	}
	if waiting.SessionKey != "wf-attempt-session" {
		t.Fatalf("waiting session = %q, want the bound attempt session", waiting.SessionKey)
	}

	if err := svc.SetWorkflowNodeModelForRouter(ctx, root.ID, run.TaskID, "execute", "haiku", "换模型验链"); err != nil {
		t.Fatalf("SetWorkflowNodeModelForRouter: %v", err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	answered, created, err := store.CreateAnsweredWorkflowNodeRun(ctx, fresh, waiting, "按 B 方案", "activity-wait-1")
	if err != nil {
		t.Fatalf("CreateAnsweredWorkflowNodeRun: %v", err)
	}
	if !created {
		t.Fatal("answered attempt was not created")
	}
	if answered.Model != "haiku" {
		t.Fatalf("answered model = %q, want haiku from the current Run graph", answered.Model)
	}
	if answered.Agent != waiting.Agent || answered.Harness != waiting.Harness || answered.CapabilityBasis != waiting.CapabilityBasis {
		t.Fatalf("answered connector/basis = %#v, want frozen %#v", answered, waiting)
	}
	if answered.SessionKey != waiting.SessionKey {
		t.Fatalf("answered session = %q, want continuation %q", answered.SessionKey, waiting.SessionKey)
	}
	if got, _ := answered.Input["user_answer"].(string); got != "按 B 方案" {
		t.Fatalf("answered input user_answer = %q", got)
	}
	unchanged, err := store.WorkflowNodeRunByKey(ctx, run.ID, "execute", "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	if unchanged.Model != "sonnet" || unchanged.Status != NodeRunWaitingUser {
		t.Fatalf("historical waiting attempt mutated: %#v", unchanged)
	}
}

// A connector chosen by capability fallback cannot serve the graph model that
// belongs to the preferred harness. The retry keeps the frozen connector and
// the dropped model instead of handing a Claude alias to Codex.
func TestRetryNodeRunKeepsDroppedModelForFallbackConnector(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{{
			ID:   "execute",
			Kind: NodeKindAgent,
			Params: map[string]any{
				"prompt":   "改代码",
				"agent":    "claude",
				"requires": []any{"unattended"},
			},
		}},
	}
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-chain-fallback-task", "wf-chain-fallback-run", graph)
	node, ok := run.Graph.node("execute")
	if !ok {
		t.Fatal("execute node missing")
	}
	resolved, basis, err := ResolveWorkflowNodeConnector(run.Graph.AgentProfileFor(node), node)
	if err != nil {
		t.Fatalf("ResolveWorkflowNodeConnector: %v", err)
	}
	if resolved.Agent != "codex" || resolved.Model != "" {
		t.Fatalf("resolved = %#v, want codex with dropped model", resolved)
	}
	original := NodeRun{
		ID: "nr-execute-1", RunID: run.ID, NodeID: "execute",
		Iteration: 0, Attempt: 1, Status: NodeRunFail,
		Agent: resolved.Agent, Harness: resolved.Harness, Model: resolved.Model,
		CapabilityBasis: basis,
	}
	// Simulate set_node_model writing a Claude alias onto a Codex-frozen node.
	setGraphNodeParam(&run.Graph, "execute", "model", "haiku")

	retried, _, err := store.CreateRetryWorkflowNodeRun(ctx, run, original)
	if err != nil {
		t.Fatalf("CreateRetryWorkflowNodeRun: %v", err)
	}
	if retried.Agent != "codex" || retried.Harness != "codex" {
		t.Fatalf("retry connector = %s/%s, want frozen codex", retried.Agent, retried.Harness)
	}
	if retried.Model != "" {
		t.Fatalf("retry model = %q, want the dropped model preserved for the fallback connector", retried.Model)
	}
	if retried.CapabilityBasis != basis {
		t.Fatalf("retry basis changed: %q", retried.CapabilityBasis)
	}
}
