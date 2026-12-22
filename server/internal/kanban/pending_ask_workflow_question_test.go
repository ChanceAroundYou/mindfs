package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type workflowQuestionFailAnswerer struct{}

func (workflowQuestionFailAnswerer) AnswerWaitingWorkflowNode(ctx context.Context, rootID, taskID, runflowNodeID, body, activityID string) (RunflowNode, bool, error) {
	return RunflowNode{}, false, errors.New("forced workflow delivery failure")
}

func (workflowQuestionFailAnswerer) AnswerWaitingWorkflowNodeWithSession(ctx context.Context, rootID, taskID, runflowNodeID, body, activityID, sessionMode, sessionKey string) (RunflowNode, bool, error) {
	return RunflowNode{}, false, errors.New("forced workflow delivery failure")
}

func workflowQuestionAskForTask(t *testing.T, store *TaskStore, taskID string) PendingAsk {
	t.Helper()
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(context.Background(), PendingAskFilter{
		Source: PendingAskSourceNode, Kind: PendingAskKindQuestion, TaskID: taskID, OpenOnly: true,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("open workflow question asks = %#v, want exactly 1", asks)
	}
	return asks[0]
}

func TestBlockedWorkflowQuestionPublishesIdempotentPendingAsk(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, run := answerHarness(t, "run-wfq-ask")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	if run.ID == "" || ask.NodeID == "" {
		t.Fatalf("ask bindings = %#v", ask)
	}
	runs, err := store.ListRunflowNodes(context.Background(), run.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRunflowNodes = %#v, %v", runs, err)
	}
	orig := runs[0]
	graphRun, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	node, ok := workflowNodeByID(graphRun.Graph, orig.NodeID)
	if !ok {
		t.Fatalf("node %s missing from graph", orig.NodeID)
	}
	output := map[string]any{"question": "选 A 还是 B？"}
	for i := 0; i < 2; i++ {
		if err := svc.ensureWorkflowBlockedQuestionAsk(ctx, store, graphRun, node, orig, output); err != nil {
			t.Fatalf("ensureWorkflowBlockedQuestionAsk #%d: %v", i+1, err)
		}
	}
	again := workflowQuestionAskForTask(t, store, task.ID)
	if again.ID != ask.ID || again.DecisionID != ask.DecisionID || again.ToolCallID != ask.ToolCallID {
		t.Fatalf("replayed ask changed identity: first=%#v second=%#v", ask, again)
	}
	if ask.NodeID != orig.NodeID || run.ID != run.ID || ask.SessionKey != orig.SessionKey {
		t.Fatalf("ask bindings = %#v, want node=%s run=%s session=%s", ask, orig.NodeID, run.ID, orig.SessionKey)
	}
	if !strings.HasPrefix(ask.ToolCallID, workflowQuestionToolCallPrefix+orig.ID+":") {
		t.Fatalf("synthetic ToolCallID = %q, want row id prefix", ask.ToolCallID)
	}
	if parsed, ok := parseWorkflowQuestionToolCallID(ask.ToolCallID); !ok || parsed != orig.ID {
		t.Fatalf("parseWorkflowQuestionToolCallID(%q) = %q, %v; want %q", ask.ToolCallID, parsed, ok, orig.ID)
	}
	if len(ask.Questions) != 1 || ask.Questions[0].ID != "q_0" || ask.Questions[0].Question != "选 A 还是 B？" || !ask.Questions[0].AllowFreeText {
		t.Fatalf("ask questions = %#v", ask.Questions)
	}
	if len(ask.ActionTarget) != 0 || ask.ActionKind != "" {
		t.Fatalf("workflow question must not carry approval action: %#v %q", ask.ActionTarget, ask.ActionKind)
	}
}

func TestAnswerAskToolRequiresAskIDOnly(t *testing.T) {
	env := &routerToolEnv{}
	spec := env.answerTool()
	props, _ := spec.InputSchema["properties"].(map[string]any)
	for _, legacy := range []string{"node_id", "session_mode", "session_key", "body"} {
		if _, ok := props[legacy]; ok {
			t.Fatalf("router_answer_ask schema still exposes legacy field %q: %#v", legacy, props)
		}
	}
	for _, required := range []string{"ask_id"} {
		if _, ok := props[required]; !ok {
			t.Fatalf("router_answer_ask schema missing %q: %#v", required, props)
		}
	}
	if _, err := spec.Handler(context.Background(), []byte(`{"body":"旧式答复","node_id":"build","session_mode":"continue","session_key":"s"}`)); err == nil {
		t.Fatal("router_answer_ask accepted a legacy body/node_id answer without ask_id")
	}
}

func TestApplyLegacyWaitingAnswerActionIsRejected(t *testing.T) {
	svc, _, _, task, _ := answerHarness(t, "run-wfq-legacy")
	activity, err := svc.ActivityServiceForRoot(task.RootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	err = activity.applyRouteAnswerAsk(context.Background(), &RouterDecision{ID: "legacy-wait"},
		task, nil, nil, RouterAction{Kind: RouterActionAnswerWaiting, Body: "我希望是A"})
	if err == nil || !strings.Contains(err.Error(), "ask_id") {
		t.Fatalf("legacy answer_waiting_node rejection = %v, want ask_id error", err)
	}
}

func TestWorkflowBlockedQuestionAnswerWakesNodeAndAcksAsk(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, _ := answerHarness(t, "run-wfq-answer")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	activity, err := svc.ActivityServiceForRoot(task.RootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	err = activity.applyRouteAnswerAsk(ctx, &RouterDecision{ID: "dec-wfq-answer"}, task, nil, nil,
		RouterAction{Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "选 A"}})
	if err != nil {
		t.Fatalf("applyRouteAnswerAsk: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 2 {
		t.Fatalf("runner calls = %d, want 2 after answering blocked node", runner.calls())
	}
	if got := runner.promptAt(1); !strings.Contains(got, "选 A") {
		t.Fatalf("retried node prompt missing answer: %q", got)
	}
	delivered, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("ask status = %q, want delivered", delivered.Status)
	}
}

func TestWorkflowQuestionAnswerDeliveryFailureReleasesClaim(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, _ := answerHarness(t, "run-wfq-fail")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	activity, err := svc.ActivityServiceForRoot(task.RootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	activity.SetNodeAnswerer(workflowQuestionFailAnswerer{})
	err = activity.applyRouteAnswerAsk(ctx, &RouterDecision{ID: "dec-wfq-fail"}, task, nil, nil,
		RouterAction{Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "选 B"}})
	if err == nil || !strings.Contains(err.Error(), "forced workflow delivery failure") {
		t.Fatalf("applyRouteAnswerAsk err = %v, want forced delivery failure", err)
	}
	current, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if current.Status != PendingAskStatusPending || current.AnswerClaimToken != "" {
		t.Fatalf("failed delivery left ask %#v, want pending with released claim", current)
	}
}

func TestCancelRunflowClosesOpenWorkflowQuestionAsk(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, _ := answerHarness(t, "run-wfq-cancel")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	if err := svc.CancelRunflow(ctx, task.RootID, task.ID, "user cancelled"); err != nil {
		t.Fatalf("CancelRunflow: %v", err)
	}
	current, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if current.Status != PendingAskStatusCancelled {
		t.Fatalf("ask status after cancel = %q, want cancelled", current.Status)
	}
}

func TestResumeNodeClosesStaleWorkflowQuestionAsk(t *testing.T) {
	svc, _, store, task, run := answerHarness(t, "run-wfq-resume")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	ctx := context.Background()
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	var row RunflowNode
	for _, nr := range nodes {
		if nr.NodeID == ask.NodeID && nr.Status == RunflowNodePending {
			row = nr
		}
	}
	if row.ID == "" {
		t.Fatalf("blocked row for %s not found in %+v", ask.NodeID, nodes)
	}
	if err := svc.ResumeSelectedNode(ctx, task.RootID, task.ID, RouterAction{
		Kind: RouterActionResumeRun, RunID: run.ID, NodeID: ask.NodeID, RunflowNodeID: row.ID,
	}); err != nil {
		t.Fatalf("ResumeSelectedNode: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	current, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if current.Status != PendingAskStatusCancelled {
		t.Fatalf("ask status after node resume = %q, want cancelled", current.Status)
	}
}

func TestReopenTaskClosesOpenWorkflowQuestionAsk(t *testing.T) {
	svc, _, store, task, _ := answerHarness(t, "run-wfq-reopen")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	ctx := context.Background()
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusCancelled, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if _, err := svc.Reopen(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "reopen"}); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	current, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if current.Status != PendingAskStatusCancelled {
		t.Fatalf("ask status after reopen = %q, want cancelled", current.Status)
	}
}

func TestDirectUserWorkflowQuestionAnswerKeepsUserIdentity(t *testing.T) {
	svc, runner, store, task, _ := answerHarness(t, "run-wfq-direct")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	if err := svc.DeliverNodeQuestionAnswer(context.Background(), "root", ask.SessionKey, ask.ToolCallID, map[string]string{"q_0": "选 B"}); err != nil {
		t.Fatalf("DeliverNodeQuestionAnswer: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	prompt := runner.promptAt(1)
	if !strings.Contains(prompt, "选 B") || !strings.Contains(prompt, "用户答复") || strings.Contains(prompt, "非用户授权") {
		t.Fatalf("direct user answer prompt identity wrong:\n%s", prompt)
	}
}
