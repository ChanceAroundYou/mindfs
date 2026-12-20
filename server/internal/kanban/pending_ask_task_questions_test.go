package kanban

import (
	"context"
	"testing"
)

func TestTaskQuestionProjectsToPendingAskAndCloses(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	run := &WorkflowRun{ID: "run-pa", TaskID: "task-1", Revision: 1, Graph: wfDef(wfNode("agent-1", NodeKindAgent))}
	if err := f.tasks.CreateWorkflowRunAndSetEngine(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if err := f.tasks.UpsertWorkflowNodeRun(ctx, NodeRun{
		ID: "nr-pa", RunID: "run-pa", NodeID: "agent-1", Attempt: 1,
		Status: NodeRunRunning, SessionKey: "sess-pa",
	}); err != nil {
		t.Fatalf("upsert node run: %v", err)
	}
	payload := `{"questions":[{"question":"继续吗？","options":[{"label":"继续"},{"label":"停止"}]}]}`
	if _, _, err := f.service.RecordTaskQuestion(ctx, TaskQuestionInput{
		TaskID: "task-1", SessionKey: "sess-pa", ToolUseID: "tool-pa",
		Body: "继续吗？", PayloadJSON: payload,
	}); err != nil {
		t.Fatalf("record question: %v", err)
	}
	store := NewPendingAskStore(f.tasks.db)
	ask, err := store.GetPendingAskByToolCall(ctx, "sess-pa", "tool-pa")
	if err != nil {
		t.Fatalf("lookup pending ask: %v", err)
	}
	if ask.Source != PendingAskSourceNode || ask.Kind != PendingAskKindQuestion ||
		ask.TaskID != "task-1" || ask.RunflowID != "run-pa" || ask.NodeID != "agent-1" ||
		ask.RootID != f.root.ID || len(ask.Questions) != 1 {
		t.Fatalf("pending ask = %#v", ask)
	}
	if _, _, err := f.service.MarkTaskQuestionAnswered(ctx, "sess-pa", "tool-pa", map[string]string{
		"q_0": "继续",
	}); err != nil {
		t.Fatalf("mark answered: %v", err)
	}
	delivered, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("reload delivered: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered || delivered.AnswerClaimToken == "" {
		t.Fatalf("delivered ask = %#v", delivered)
	}
	answer := delivered.Answer.Values["q_0"]
	if len(answer.Selected) != 1 || answer.Selected[0] != "opt_0" {
		t.Fatalf("answer = %#v, want opt_0", answer)
	}

	if _, _, err := f.service.RecordTaskQuestion(ctx, TaskQuestionInput{
		TaskID: "task-1", SessionKey: "sess-pa", ToolUseID: "tool-pa-2",
		Body: "再确认", PayloadJSON: payload,
	}); err != nil {
		t.Fatalf("record second question: %v", err)
	}
	if closed, err := f.service.CloseOpenTaskQuestions(ctx, "sess-pa", "turn ended"); err != nil || closed != 1 {
		t.Fatalf("close questions = %d, %v", closed, err)
	}
	closedAsk, err := store.GetPendingAskByToolCall(ctx, "sess-pa", "tool-pa-2")
	if err != nil || closedAsk.Status != PendingAskStatusCancelled {
		t.Fatalf("closed ask = %#v, %v", closedAsk, err)
	}
}
