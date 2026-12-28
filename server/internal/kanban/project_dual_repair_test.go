package kanban

import (
	"context"
	"reflect"
	"testing"
)

func TestProjectDualRepair(t *testing.T) {
	ctx := context.Background()
	f := newLCCloseout(t)
	otherID := f.tasks["task-b"]
	asks := NewPendingAskStore(f.store.db)
	_, err := asks.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "other-question", TaskID: otherID, Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		SessionKey: RouterQuestionPendingAskSession(otherID),
		Questions:  []PendingAskQuestion{{ID: "q", Question: "需要什么格式？", Options: []PendingAskOption{{ID: "a", Label: "文本"}, {ID: "b", Label: "表格"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	filter := PendingAskFilter{TaskID: otherID}
	before, err := asks.ListOpenPendingAsks(ctx, filter)
	if err != nil || len(before) != 1 {
		t.Fatalf("initial question: %+v %v", before, err)
	}
	otherBefore, err := f.store.GetTask(ctx, otherID)
	if err != nil {
		t.Fatal(err)
	}
	approval := f.request(t, "request_repair", map[string]any{"node_run_id": "node-closeout", "instruction": "核对产物后修正"}, true)
	f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(approval.RootID, approval.TaskID): {done: make(chan struct{})}}
	f.approve(t, approval)
	f.svc.workflowDrives = nil
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	if err != nil || row.Status != RunflowNodePending || row.RunID != "run-closeout" || row.NodeID != "build" {
		t.Fatalf("repair node: %+v %v", row, err)
	}
	// Reopen the persisted store and run the same recovery path used at startup.
	root := f.store.root
	f.rs.Close()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc := NewService(testRoots{root: root})
	svc.SetWriterGate(NewWriterGate())
	// Capture the startup wake before manually stepping the same node.
	// Otherwise the asynchronous driver competes with this test for its claim.
	drive := &workflowDrive{done: make(chan struct{})}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, approval.TaskID): drive}
	plan, err := svc.recoverRunflowsOnStartup(ctx, root.ID, reopened, nil)
	if err != nil || !drive.pending || !reflect.DeepEqual(plan.ResumeRunflowNodeIDs, []string{"node-closeout"}) || len(plan.UnknownTaskIDs) != 0 {
		t.Fatalf("startup repair plan: %+v %v", plan, err)
	}
	run, err := reopened.RunflowByID(ctx, "run-closeout")
	if err != nil {
		t.Fatal(err)
	}
	row, err = reopened.RunflowNodeByID(ctx, "node-closeout")
	if err != nil || row.Status != RunflowNodePending || row.RunID != run.ID {
		t.Fatalf("recovered repair: %+v %v", row, err)
	}
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	result, err := svc.RunWorkflowNodeAttempt(ctx, reopened, run, run.Graph.Nodes[0], row)
	if err != nil || result.Status != RunflowNodeSuccess || runner.runCalls != 1 || runner.execs[0].RunflowNode.ID != "node-closeout" || runner.execs[0].RunflowNode.RunID != "run-closeout" {
		t.Fatalf("repair execution: %+v calls=%d err=%v", result, runner.runCalls, err)
	}
	var count int
	if err := reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM runflows WHERE task_id=?`, f.tasks["task-a"]).Scan(&count); err != nil || count != 1 {
		t.Fatalf("run count %d: %v", count, err)
	}
	after, err := NewPendingAskStore(reopened.db).ListOpenPendingAsks(ctx, filter)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("other question changed: before=%+v after=%+v err=%v", before, after, err)
	}
	otherAfter, err := reopened.GetTask(ctx, otherID)
	if err != nil || !reflect.DeepEqual(otherBefore, otherAfter) {
		t.Fatalf("other task changed: before=%+v after=%+v err=%v", otherBefore, otherAfter, err)
	}
}
