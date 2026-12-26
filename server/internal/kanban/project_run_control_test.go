package kanban

import (
	"context"
	"testing"
)

func TestProjectRunControlBoundQuestion(t *testing.T) {
	f := newLCCloseout(t)
	ctx := context.Background()
	id := f.tasks["task-a"]
	if _, err := f.store.db.Exec("UPDATE runflow_nodes SET status='running',session_key='session-A' WHERE id='node-closeout'"); err != nil {
		t.Fatal(err)
	}
	ask, err := NewPendingAskStore(f.store.db).CreatePendingAsk(ctx, PendingAskCreate{
		ID: "node-ask", RootID: f.rootID, TaskID: id, RunflowID: "run-closeout", NodeID: "build",
		Source: PendingAskSourceNode, Kind: PendingAskKindQuestion, SessionKey: "session-A", ToolCallID: "call-a",
		Questions: []PendingAskQuestion{{ID: "q_0", Question: "选择验证项", Options: []PendingAskOption{{ID: "o_0", Label: "A"}, {ID: "o_1", Label: "B"}}}}, DecisionID: "ask-decision:control"})
	if err != nil {
		t.Fatal(err)
	}
	port := &fakeQuestionDeliverer{}
	f.svc.SetNodeQuestionDeliverer(port)
	control := &projectRunControl{Mode: "answer", Revision: 2, Reason: "用户已选择", AskID: ask.ID, Answers: map[string]string{"q_0": "B"}}
	fields := map[string]any{"control": control}
	f.request(t, "control_run", fields, false)
	control.Revision = 1
	card := f.request(t, "control_run", fields, true)
	if port.calls != 0 {
		t.Fatal("answer before approval")
	}
	control.AskID = card.ID
	f.request(t, "control_run", fields, false)
	f.approve(t, card)
	if port.calls != 1 || port.answers["q_0"] != "B" || port.sessionKey != "session-A" {
		t.Fatalf("answer delivery %+v", port)
	}
}
