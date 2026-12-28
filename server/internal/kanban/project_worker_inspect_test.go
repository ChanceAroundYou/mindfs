package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func supervisionRow(t *testing.T, f *lcCloseoutFixture) RunflowNode {
	t.Helper()
	ctx := t.Context()
	id := runflowNodeID(f.runID, "build", "", 0)
	_, err := f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET id=?, status='running', execution_gen=3, session_key='local-worker',started_at=? WHERE id='node-closeout'`, id, time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "set test row")
	run, err := f.store.RunflowForTask(ctx, f.tasks["task-a"])
	must(t, err, "current run")
	row, err := f.store.RunflowNodeByID(ctx, id)
	must(t, err, "current execution")
	if run.ID != f.runID || run.TaskID != f.tasks["task-a"] || row.RunID != run.ID || row.ExecutionGen != 3 || row.Status != RunflowNodeRunning || row.SessionKey == "" {
		t.Fatal("wrong execution")
	}
	return row
}

func TestProjectWorkerInspectExecution(t *testing.T) {
	f := newLCCloseout(t)
	row := supervisionRow(t, f)
	ctx := t.Context()
	task := f.tasks["task-a"]
	event, err := f.store.AppendRunflowEvent(ctx, RunflowEvent{RunID: row.RunID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: WorkflowEventNodeAgentDone, Payload: map[string]any{"execution_gen": row.ExecutionGen}})
	must(t, err, "receipt")
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "operator-dialog-pilot", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	reader := &fakeTranscriptReader{blocks: map[string][]RouterTranscriptBlock{row.SessionKey: {{Type: "text", Text: "first"}, {Type: "text", Text: " "}, {Type: "tool"}, {Type: "text", Text: "last"}}}}
	f.svc.SetRouterTranscriptReader(reader)
	f.svc.SetRouterToolCallReplayReader(&fakeToolCallReader{calls: map[string][]RouterToolCallBlock{row.SessionKey: {{Kind: "execute", Status: "complete", Body: "private-input"}}}})
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		call := func(name string, args map[string]any) map[string]any {
			t.Helper()
			raw, err := json.Marshal(args)
			must(t, err, "marshal")
			if tools[name].Handler == nil {
				t.Fatalf("missing %s", name)
			}
			reply, err := tools[name].Handler(ctx, raw)
			must(t, err, "%s", name)
			if strings.Contains(reply, row.SessionKey) || strings.Contains(reply, "private-input") {
				t.Fatal("private field exposed")
			}
			var out map[string]any
			must(t, json.Unmarshal([]byte(reply), &out), "decode")
			return out
		}
		for _, view := range []string{"nodes", "receipts"} {
			data := call("project_inspect", map[string]any{"task": task, "view": view})
			items, _ := data["items"].([]any)
			if len(items) == 0 {
				t.Fatalf("no %s", view)
			}
			item := items[0].(map[string]any)
			if item["node_run_id"] != row.ID || item["run_id"] != row.RunID || item["task_id"] != task {
				t.Fatalf("wrong %s", view)
			}
			if item["execution_gen"] != "3" || view == "receipts" && item["type"] != event.Type {
				t.Fatalf("wrong %s evidence", view)
			}
			t.Log(view, item["node_run_id"], item["execution_gen"], item["started_at"], item["type"], item["created_at"])
		}
		for i, want := range []string{"last", "first", "", ""} {
			offset := []int{0, 1, 2, 999}[i]
			data := call("router_read_node_session", map[string]any{"node_run_id": row.ID, "offset": offset})
			text, _ := data["text"].(string)
			if data["execution_gen"] != float64(3) || text != want || data["run_id"] != row.RunID || data["tool_evidence"] != "completed_only" || data["completed_calls"] != float64(1) || (i == 0) != (data["next_offset"] != nil) || (want == "") != (data["text_state"] == "empty") {
				t.Errorf("wrong page %d", offset)
			}
		}
		return nil
	}
	f.postAndServe(t, "inspect", "读取执行行")
}

func TestProjectWorkerControlExecution(t *testing.T) {
	f := newLCCloseout(t)
	row := supervisionRow(t, f)
	if hint := projectCloseoutRun(t.Context(), f.store, f.tasks["task-a"]); hint == nil || len(hint.Nodes) != 1 || hint.Nodes[0].NodeRunID != row.ID {
		t.Error("execution omitted from node hints")
	}
	card := f.request(t, "control_node", map[string]any{"node_run_id": row.ID, "operation": "send", "instruction": newID("marker")}, true)
	f.approve(t, card)
}

func TestProjectWorkerSilentProgress(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	reader := &replayToolReader{blocks: map[string][]RouterToolCallBlock{}}
	f.svc.SetRouterToolCallReplayReader(reader)
	f.probe(true, time.Time{})
	f.sweep(start)
	reader.blocks[f.session] = []RouterToolCallBlock{{TurnID: "turn", CallID: "edit", Status: "complete", Kind: "edit"}}
	f.sweep(start.Add(11 * time.Minute))
	if len(f.events()) != 0 {
		t.Fatal("new completed edit while text silent marked stalled")
	}
}

// The driver may restart an execution in place without changing the session
// or binding version. A queued correction belongs only to the approved generation.
func TestProjectWorkerQueuedBeforeRestart(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET status='running',session_key='local-worker' WHERE id='node-closeout'")
	must(t, err, "running")
	run, err := f.store.RunflowForTask(ctx, f.tasks["task-a"])
	must(t, err, "current run")
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "row")
	if row.RunID != run.ID || run.ID != f.runID || row.ExecutionGen != 0 || row.Status != RunflowNodeRunning {
		t.Fatal("wrong target")
	}
	sender := &recordingCommentSender{}
	f.svc.WorkflowCommentSenderPort = sender
	marker := newID("correction")
	card := f.request(t, "control_node", map[string]any{"node_run_id": row.ID, "operation": "send", "instruction": marker}, true)
	f.approve(t, card)
	pending, err := f.store.ListOpenWorkflowComments(ctx, run.TaskID)
	must(t, err, "queue")
	if len(pending) != 1 || pending[0].Body != marker || len(sender.calls) != 0 {
		t.Fatal("expected single queued message before restart")
	}
	changed, err := f.store.RequeueRunflowNode(ctx, row, "restart")
	must(t, err, "restart")
	next, err := f.store.RunflowNodeByID(ctx, row.ID)
	must(t, err, "next row")
	if !changed || next.ExecutionGen != row.ExecutionGen+1 || next.SessionKey != row.SessionKey || next.BindingVersion != row.BindingVersion {
		t.Fatal("expected same binding, new generation")
	}
	must(t, f.store.BeginRunflowNode(ctx, next, time.Now()), "begin")
	if err := f.store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err == nil {
		t.Fatal("late result accepted")
	}
	must(t, f.store.FinishRunflowNode(ctx, next, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil), "finish")
	next.Status = RunflowNodeSuccess
	must(t, f.svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, f.store, run, next, next.Status), "drain")
	msg, err := f.store.MessageQueue().GetMessage(ctx, pending[0].DeliveryID)
	must(t, err, "blocked correction")
	if msg.State != MessageStateBlocked {
		t.Errorf("stale correction state %s", msg.State)
	}
	if len(sender.calls) != 0 {
		t.Fatal("old queued correction reached replacement execution")
	}
}
