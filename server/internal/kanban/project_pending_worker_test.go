package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestProjectPendingWorkerQuestionRoundTrip(t *testing.T) {
	f := newLCCloseout(t)
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	ctx := t.Context()
	id := f.tasks["task-a"]
	_, err := f.store.db.Exec("UPDATE runflow_nodes SET status='running',session_key='session-A' WHERE id='node-closeout'")
	must(t, err, "running")
	in := PendingAskCreate{ID: "q-worker", RootID: f.rootID, TaskID: id, RunflowID: f.runID, NodeID: "build", Source: PendingAskSourceNode, Kind: PendingAskKindQuestion, SessionKey: "session-A", ToolCallID: "call-a", Questions: []PendingAskQuestion{{ID: "q_0", Question: "请确认基线 " + strings.Repeat("证据", 45) + " 1ca6a9ff", Options: []PendingAskOption{{ID: "o_0", Label: "hold"}, {ID: "o_1", Label: "go"}}}}, DecisionID: "ask-decision:worker"}
	asks := NewPendingAskStore(f.store.db)
	ask, err := asks.CreatePendingAsk(ctx, in)
	must(t, err, "ask")
	inspect := func(key string) string {
		var result string
		f.next = func(c context.Context, r RouterAgentRequest) error {
			for _, tool := range r.Tools {
				if tool.Name != "project_inspect" {
					continue
				}
				input, _ := json.Marshal(map[string]string{"task": id, "view": "pending"})
				var e error
				result, e = tool.Handler(c, input)
				return e
			}
			return fmt.Errorf("missing project_inspect")
		}
		f.postAndServe(t, key, "核对当前待答")
		return result
	}
	for _, tc := range []struct{ col, val string }{{"user_id", "different-account"}, {"session_key", "other-session"}, {"runflow_id", "old-run"}} {
		_, err = f.store.db.Exec("UPDATE pending_asks SET "+tc.col+"=? WHERE id=?", tc.val, ask.ID)
		must(t, err, "detached")
		if s := inspect("wrong-" + tc.col); strings.Contains(s, "1ca6a9ff") {
			t.Fatalf("foreign question %s", s)
		}
		ctrl := &projectRunControl{Mode: "answer", Revision: 1, Reason: "hold", AskID: ask.ID, Answers: map[string]string{"q_0": "hold"}}
		f.request(t, "control_run", map[string]any{"control": ctrl}, false)
		_, err = f.store.db.Exec("UPDATE pending_asks SET user_id='', session_key=?,runflow_id=? WHERE id=?", in.SessionKey, f.runID, ask.ID)
		must(t, err, "restore")
	}
	result := inspect("original")
	var v struct {
		Questions []struct {
			ID        string               `json:"ask_id"`
			Questions []PendingAskQuestion `json:"questions"`
			Revision  int                  `json:"revision"`
		} `json:"worker_questions"`
	}
	if json.Unmarshal([]byte(result), &v) != nil || len(v.Questions) != 1 || v.Questions[0].ID != ask.ID || len(v.Questions[0].Questions) != 1 || v.Questions[0].Questions[0].Question != in.Questions[0].Question || len(v.Questions[0].Questions[0].Options) != 2 {
		t.Fatalf("missing bound question %s", result)
	}
	entry := v.Questions[0]
	port := &fakeQuestionDeliverer{}
	f.svc.SetNodeQuestionDeliverer(port)
	ctrl := &projectRunControl{Mode: "answer", Revision: entry.Revision, Reason: "保持冻结", AskID: entry.ID, Answers: map[string]string{entry.Questions[0].ID: entry.Questions[0].Options[0].Label}}
	card := f.request(t, "control_run", map[string]any{"control": ctrl}, true)
	if port.calls != 0 {
		t.Fatal("replied before approval")
	}
	f.approve(t, card)
	if port.calls != 1 || port.answers["q_0"] != "hold" || port.sessionKey != "session-A" {
		t.Fatalf("wrong delivery %+v", port)
	}
	if s := inspect("done"); strings.Contains(s, "1ca6a9ff") {
		t.Fatal("terminal question resurfaced")
	}
}
