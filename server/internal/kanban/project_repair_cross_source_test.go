package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestProjectRepairCrossSourceLineAnchor(t *testing.T) {
	a := projectRepairLineAnchor("a.txt", `value = "a  b"`)
	if a == "" || a != projectRepairLineAnchor("a.txt", `value = "a  b"`) {
		t.Fatal("missing stable anchor")
	}
	for _, b := range [][2]string{{"b.txt", `value = "a  b"`}, {"a.txt", `value = "a b"`}, {"../a.txt", `value = "a  b"`}, {"/a.txt", `value = "a  b"`}, {"a.txt", "line\nline"}, {"", "value"}} {
		got := projectRepairLineAnchor(b[0], b[1])
		if got == a {
			t.Fatalf("different or invalid evidence matched: %#v", b)
		}
	}
}

func TestProjectRepairCrossSourceHistoricalReviewThenFailure(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "cross-source-task", "cross-source-run", agentGraph("worker"))
	if err := projectReviewSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES('old-review',?,?,'failed','{}','{}',?,?,?)`, run.TaskID, run.ID, run.Revision, run.GraphHash, past); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(projectReviewDefect{Path: "a.txt", Actual: "result = 0"})
	if _, err := store.db.ExecContext(ctx, `INSERT INTO project_review_defects VALUES('old-review',?,?,?,?)`, run.TaskID, run.ID, string(raw), past); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "review_defect:old", "source_kind": "review_defect", "source_id": "old-review", "category": "defect"}, CreatedAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "session")
	failure := map[string]any{"counterexample": map[string]any{"command": "check", "input": "case", "actual": "result = 0", "path": "a.txt"}}
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeFail, failure, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	row, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err = store.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM runflow_events WHERE run_id=? AND type=? AND node_run_id=?`, run.ID, WorkflowEventNodeFailed, row.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	src := projectRepairSource{Kind: "failure", ID: run.ID, Seq: seq}
	if err = preflightProjectRepairFact(ctx, store, run, row, &src); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("review to failure duplicate: %v", err)
	}
	// A changed complete line and a failure with no path are not inferred to be
	// the same fact, even when their free-form descriptions are otherwise equal.
	for _, counter := range []map[string]any{
		{"command": "check", "input": "case", "actual": "result = 2", "path": "a.txt"},
		{"command": "check", "input": "case", "actual": "result = 0"},
	} {
		row.Output = map[string]any{"counterexample": counter}
		body, _ := json.Marshal(row.Output)
		if _, err = store.db.ExecContext(ctx, `UPDATE runflow_nodes SET output_json=? WHERE id=?`, string(body), row.ID); err != nil {
			t.Fatal(err)
		}
		if err = preflightProjectRepairFact(ctx, store, run, row, &src); err != nil {
			t.Fatalf("distinct or unanchored failure blocked: %v", err)
		}
	}
}

func TestProjectRepairCrossSourceHistoricalFailureGeneration(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "cross-source-history-task", "cross-source-history-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "session")
	output := map[string]any{"counterexample": map[string]any{"command": "check", "input": "case", "actual": "result = 0", "path": "a.txt"}}
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeFail, output, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := store.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM runflow_events WHERE run_id=? AND type=? AND node_run_id=?`, run.ID, WorkflowEventNodeFailed, row.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "failure:old", "source_kind": "failure", "source_id": run.ID, "source_seq": seq, "category": "defect"}, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check := func() bool {
		t.Helper()
		tx, e := store.db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		found, e := projectRepairAnchorConsumedTx(ctx, tx, run.TaskID, "review_defect", projectRepairLineAnchor("a.txt", "result = 0"))
		if e != nil {
			t.Fatal(e)
		}
		return found
	}
	if !check() {
		t.Fatal("recoverable historical failure not recognized")
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameKind, err := projectRepairAnchorConsumedTx(ctx, tx, run.TaskID, "failure", projectRepairLineAnchor("a.txt", "result = 0"))
	if err != nil {
		t.Fatal(err)
	}
	if sameKind {
		t.Fatal("cross-source key changed existing same-kind rules")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id=?`, row.ID); err != nil {
		t.Fatal(err)
	}
	if check() {
		t.Fatal("later node generation used as historical evidence")
	}
}
