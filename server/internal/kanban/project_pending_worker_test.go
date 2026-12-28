package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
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
	inspect := func(key string, selectedTask ...string) string {
		selected := id
		if len(selectedTask) > 0 {
			selected = selectedTask[0]
		}
		var result string
		f.next = func(c context.Context, r RouterAgentRequest) error {
			for _, tool := range r.Tools {
				if tool.Name != "project_inspect" {
					continue
				}
				input, _ := json.Marshal(map[string]string{"task": selected, "view": "pending"})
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
	sensitive := append([]PendingAskQuestion(nil), in.Questions...)
	sensitive[0].Question = "api_key=abcdefghijklmnopqrstuvwx"
	replaceQuestion := func(q []PendingAskQuestion) {
		raw, err := json.Marshal(q)
		must(t, err, "question")
		_, err = f.store.db.Exec("UPDATE pending_asks SET questions_json=? WHERE id=?", string(raw), ask.ID)
		must(t, err, "change question")
	}
	replaceQuestion(sensitive)
	if s := inspect("requires-user", ""); !strings.Contains(s, `"requires_user":true`) || strings.Contains(s, "abcdefghijklmnop") {
		t.Fatal("sensitive question incorrectly exposed")
	}
	f.request(t, "control_run", map[string]any{"control": &projectRunControl{Mode: "answer", Revision: 1, Reason: "继续", AskID: ask.ID, Answers: map[string]string{"q_0": "hold"}}}, false)
	replaceQuestion(in.Questions)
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
	if s := inspect("omitted-task", ""); !strings.Contains(s, ask.ID) {
		t.Fatalf("omitted task missed current worker question: %s", s)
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

func TestProjectInspectCompletedReasonIsBoundedAndClassified(t *testing.T) {
	f := newLCCloseout(t)
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	id := f.tasks["task-a"]
	reason := "api_key=abcdefghijklmnopqrstuvwx " + strings.Repeat("z", 300)
	must(t, f.store.AddEvent(t.Context(), TaskEvent{ID: "event-completed-reason", TaskID: id, Type: "completed", Payload: eventPayload(map[string]any{"reason": reason}), CreatedAt: time.Now().UTC()}), "completed reason")
	var result string
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			input, _ := json.Marshal(map[string]string{"task": id, "view": "events"})
			var err error
			result, err = tool.Handler(ctx, input)
			return err
		}
		return fmt.Errorf("missing project_inspect")
	}
	f.postAndServe(t, "completed-reason", "查看完成理由")
	if strings.Contains(result, "abcdefghijklmnopqrstuvwx") || !strings.Contains(result, "untrusted_claim") || !strings.Contains(result, "event-completed-reason") || strings.Contains(result, strings.Repeat("z", 181)) {
		t.Fatalf("completion reason was not safely classified: %s", result)
	}
	if strings.Contains(result, "reason_class") || strings.Contains(result, "current_completion_status") {
		t.Fatalf("event reason was presented as an acceptance result: %s", result)
	}
}

func TestProjectPendingMultipleTasksAndOwnerAnswer(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	user := f.svc.ApprovalUser()
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: user, ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	must(t, f.svc.SetProjectDialogActionPilot(nil), "remove temporary registration")
	f.svc.SetApprovalCreator(nil)
	f.switchTaskToProject(t, "task-b")
	second := f.tasks["task-b"]
	runB := &Runflow{ID: "run-second", TaskID: second, Revision: 1, Graph: wfDef(wfNode("build", NodeKindAgent))}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, runB), "second run")
	asks := NewPendingAskStore(f.store.db)
	for _, tc := range []struct {
		task, run, node, session string
		count                    int
	}{
		{f.tasks["task-a"], f.runID, "node-closeout", "first", 10},
		{second, runB.ID, "node-second", "second", 1},
	} {
		_, err := f.svc.BindProjectTask(ctx, f.rootID, tc.task, 2, user)
		must(t, err, "bind")
		must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: tc.node, RunID: tc.run, NodeID: "build", Status: RunflowNodeRunning, SessionKey: tc.session}), "waiting node")
		for j := 0; j < tc.count; j++ {
			key := fmt.Sprintf("%s-%d", tc.session, j)
			_, err = asks.CreatePendingAsk(ctx, PendingAskCreate{ID: key, RootID: f.rootID, TaskID: tc.task, RunflowID: tc.run, NodeID: "build",
				Source: PendingAskSourceNode, Kind: PendingAskKindQuestion, SessionKey: tc.session, ToolCallID: "call-" + key,
				Questions: []PendingAskQuestion{{ID: "q_0", Question: "确认既定基线", Options: []PendingAskOption{{ID: "o_0", Label: "hold"}, {ID: "o_1", Label: "go"}}}}, DecisionID: "ask:" + key})
			must(t, err, "worker ask")
		}
	}
	port := &fakeQuestionDeliverer{}
	f.svc.SetNodeQuestionDeliverer(port)
	f.next = func(call context.Context, req RouterAgentRequest) error {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		for _, off := range []int{0, 10} {
			raw, _ := json.Marshal(map[string]any{"view": "pending", "offset": off})
			reply, err := tools["project_inspect"].Handler(call, raw)
			if err != nil {
				return err
			}
			var page struct {
				Questions []struct {
					ID   string `json:"ask_id"`
					Task string `json:"task_id"`
				} `json:"worker_questions"`
				Next      int `json:"worker_questions_next_offset"`
				Truncated bool
			}
			if json.Unmarshal([]byte(reply), &page) != nil {
				return fmt.Errorf("bad page: %s", reply)
			}
			if off == 0 {
				if len(page.Questions) != 10 || !page.Truncated || page.Next != 10 {
					return fmt.Errorf("first page: %s", reply)
				}
			} else if len(page.Questions) != 1 || page.Truncated || page.Questions[0].ID != "second-0" || page.Questions[0].Task != second {
				return fmt.Errorf("second page: %s", reply)
			}
		}
		ctrl := &projectRunControl{Mode: "answer", Revision: 1, Reason: "保持既定基线", AskID: "second-0", Answers: map[string]string{"q_0": "hold"}}
		got, err := lcInvokeActionTool(call, tools["project_control_run"], map[string]any{"task_id": second, "run_id": runB.ID, "action_seq": 0, "control": ctrl})
		if err != nil || !got.Processed {
			return fmt.Errorf("owner answer %+v: %v", got, err)
		}
		return nil
	}
	f.postAndServe(t, "pending-both", "按已确定的基线处理")
	if port.calls != 1 || port.sessionKey != "second" || port.answers["q_0"] != "hold" {
		t.Fatalf("wrong worker delivery %+v", port)
	}
}
