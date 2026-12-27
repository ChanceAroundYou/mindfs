package kanban

import (
	"context"
	"encoding/json"
	"testing"
)

func TestCloseoutRecoveryReceipt(t *testing.T) {
	ctx := context.Background()
	f := newLCCloseout(t)
	task := f.tasks["task-a"]
	seq := 0
	sel := RouterSelection{Agent: "codex", Model: "test", Effort: "high"}
	base := ProjectDeliveryBaseline{Git: true, Root: "/repo", Commit: "abc"}
	stamp, _ := json.Marshal(struct {
		Revision int
		Graph    string
		Baseline ProjectDeliveryBaseline
	}{1, "graph", base})
	p := projectCloseoutProposal{Kind: "review", Args: projectCloseoutArgs{TaskID: task, RunID: f.runID, ActionSeq: &seq, Reviewer: &sel}, Stamp: string(stamp)}
	r := projectActionResume{store: f.store}
	if err := projectReviewSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	selection, _ := json.Marshal(sel)
	baseline, _ := json.Marshal(base)
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES(?,?,?,'passed',?,?,?,?,?)`, p.actionID(), task, f.runID, string(selection), string(baseline), 1, "graph", "now")
	if err != nil {
		t.Fatal(err)
	}
	if err = r.verifyCloseoutReceipt(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Args.RunID = "other"
	if err = r.verifyCloseoutReceipt(ctx, p); err == nil {
		t.Fatal("wrong run accepted")
	}
	p.Kind = "complete_task"
	p.Decision = "decision-1"
	p.Args.RunID = f.runID
	if err = f.store.UpsertTaskCompletion(ctx, TaskCompletion{TaskID: task, RunID: f.runID, Status: CompletionStatusCompleted, DecisionID: "other"}); err != nil {
		t.Fatal(err)
	}
	if err = r.verifyCloseoutReceipt(ctx, p); err == nil {
		t.Fatal("other decision accepted")
	}
	p.Kind = "archive_task"
	if err = r.verifyCloseoutReceipt(ctx, p); err == nil {
		t.Fatal("archive without receipt accepted")
	}
}
