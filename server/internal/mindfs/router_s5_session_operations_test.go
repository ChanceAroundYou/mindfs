package mindfs

import (
	"context"
	"strings"
	"testing"
	"time"
)

type sessionOpsFakeRunner struct{ calls []WorkflowNodeExecution }

func (f *sessionOpsFakeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	f.calls = append(f.calls, exec)
	if exec.SessionStrategy == SessionStrategyNew {
		return "sess-new-" + exec.Node.ID, nil
	}
	return strings.TrimSpace(exec.BoundSessionKey), nil
}

func (f *sessionOpsFakeRunner) RunWorkflowNode(_ context.Context, _ WorkflowNodeExecution) (WorkflowNodeResult, error) {
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}, nil
}

type sessionOpsCanceller struct{ calls int }

func (c *sessionOpsCanceller) CancelWorkflowNode(_ context.Context, _ RunflowNode) error {
	c.calls++
	return nil
}

func s5SessionOpsFixture(t *testing.T) (*TaskStore, *Service, *Runflow, string, RunflowNode) {
	t.Helper()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-s5-ops", "run-s5-ops", twoAgentGraph())
	svc.SetWorkflowNodeRunner(&sessionOpsFakeRunner{})
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-old")
	rows, err := store.ListRunflowNodes(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	latest, ok := latestTopLevelRow(rows, "execute")
	if !ok {
		t.Fatal("missing execute row")
	}
	return store, svc, run, root.ID, latest
}

func s5SessionOpsFailedFixture(t *testing.T) (*TaskStore, *Service, *Runflow, string, RunflowNode) {
	t.Helper()
	store, svc, run, rootID, latest := s5SessionOpsFixture(t)
	if err := store.FinishRunflowNode(context.Background(), latest, RunflowNodeFail, nil, time.Now(), "fail", nil); err != nil {
		t.Fatal(err)
	}
	failed, err := store.RunflowNodeByID(context.Background(), latest.ID)
	if err != nil {
		t.Fatal(err)
	}
	return store, svc, run, rootID, failed
}

func TestSetNodeSessionUnbindRequiresExplicitResumePolicy(t *testing.T) {
	ctx := context.Background()
	store, svc, run, rootID, latest := s5SessionOpsFailedFixture(t)
	if err := svc.ApplyWorkflowNodeSessionOperationForRouter(ctx, rootID, run.TaskID, "execute", SessionOpUnbind, "", "换会话"); err != nil {
		t.Fatalf("unbind: %v", err)
	}
	row, err := store.RunflowNodeByID(ctx, latest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.SessionKey != "" || row.BindingVersion != latest.BindingVersion+1 {
		t.Fatalf("after unbind: key=%q version=%d", row.SessionKey, row.BindingVersion)
	}
	node := WorkflowNode{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改代码"}}
	if _, err := svc.StartWorkflowNode(ctx, store, run, node, row); err == nil {
		t.Fatal("detached node silently created a new session")
	}
	row.Input = map[string]any{workflowNodeSessionModeKey: RouterSessionModeNew}
	if _, err := svc.StartWorkflowNode(ctx, store, run, node, row); err != nil {
		t.Fatalf("explicit new_session resume: %v", err)
	}
}

func TestSetNodeSessionNewAndRestoreHistory(t *testing.T) {
	ctx := context.Background()
	store, svc, run, rootID, latest := s5SessionOpsFailedFixture(t)
	if err := svc.ApplyWorkflowNodeSessionOperationForRouter(ctx, rootID, run.TaskID, "execute", SessionOpNew, "", "开新会话"); err != nil {
		t.Fatalf("new_session: %v", err)
	}
	rotated := latestAttemptRow(t, store, run.ID, "execute")
	if rotated.SessionKey != "sess-new-execute" || rotated.BindingVersion != latest.BindingVersion+1 {
		t.Fatalf("new session row = %+v", rotated)
	}
	withHistory, err := store.WorkflowNodesWithHistory(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var historyNode RunflowNode
	for _, row := range withHistory {
		if row.ID == latest.ID {
			historyNode = row
		}
	}
	if len(historyNode.SessionHistory) == 0 || historyNode.SessionHistory[0] != "sess-old" {
		t.Fatalf("history = %v, want sess-old", historyNode.SessionHistory)
	}
	if len(historyNode.SessionSwitchHistory) == 0 || historyNode.SessionSwitchHistory[0].Reason != "开新会话" || historyNode.SessionSwitchHistory[0].SwitchedAt == "" {
		t.Fatalf("switch history = %+v", historyNode.SessionSwitchHistory)
	}
	if err := svc.ApplyWorkflowNodeSessionOperationForRouter(ctx, rootID, run.TaskID, "execute", SessionOpRestore, "sess-old", "恢复旧会话"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	restored := latestAttemptRow(t, store, run.ID, "execute")
	if restored.SessionKey != "sess-old" {
		t.Fatalf("restored session = %q", restored.SessionKey)
	}
}

func TestSetNodeSessionRunningInterruptsBeforeSwitch(t *testing.T) {
	ctx := context.Background()
	store, svc, run, rootID, latest := s5SessionOpsFixture(t)
	canceller := &sessionOpsCanceller{}
	svc.SetWorkflowNodeCanceller(canceller)
	if err := svc.ApplyWorkflowNodeSessionOperationForRouter(ctx, rootID, run.TaskID, "execute", SessionOpUnbind, "", "运行中解绑"); err != nil {
		t.Fatalf("running unbind: %v", err)
	}
	if canceller.calls != 1 {
		t.Fatalf("canceller calls = %d, want 1", canceller.calls)
	}
	row, err := store.RunflowNodeByID(ctx, latest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.SessionKey != "" {
		t.Fatalf("running row session = %q, want empty", row.SessionKey)
	}
}

func TestSetNodeSessionToolRecordsExplicitOperation(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-s5-tool", "run-s5-tool", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-old")
	env := nodeAdminToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_set_node_session")
	out, err := tool.Handler(context.Background(), []byte(`{"node_id":"execute","operation":"unbind","reason":"重置"}`))
	if err != nil {
		t.Fatalf("unbind tool: %v", err)
	}
	if !strings.Contains(out, `"kind":"set_node_session"`) {
		t.Fatalf("output = %q", out)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].SessionOperation != SessionOpUnbind {
		t.Fatalf("actions = %+v", actions)
	}
	if err := validateRouterActions(env.brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("validate unbind: %v", err)
	}
}
