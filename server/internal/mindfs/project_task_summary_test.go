package mindfs

import (
	"context"
	"testing"
)

func TestProjectTaskReviewDistinguishesUninitializedFromNoRecord(t *testing.T) {
	f := newLCConsumeFixture(t, "review-state", false)
	ctx := context.Background()
	store := f.store(t)
	task := Task{ID: "review-task", RootID: f.root}
	review, err := projectTaskReview(ctx, store, task, nil)
	if err != nil || review.Status != "not_initialized" {
		t.Fatalf("missing review table was collapsed into not_requested: review=%+v err=%v", review, err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TABLE project_review_evidence_missing(id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := projectTaskReview(ctx, store, task, nil); err == nil {
		t.Fatal("partially initialized review schema was treated as a fresh project")
	}
	if _, err := store.db.ExecContext(ctx, `DROP TABLE project_review_evidence_missing`); err != nil {
		t.Fatal(err)
	}
	if err := projectReviewSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	review, err = projectTaskReview(ctx, store, task, nil)
	if err != nil || review.Status != "not_requested" {
		t.Fatalf("initialized table with no row should mean not_requested: review=%+v err=%v", review, err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE project_delivery_reviews RENAME COLUMN status TO unreadable`); err != nil {
		t.Fatal(err)
	}
	if _, err := projectTaskReview(ctx, store, task, nil); err == nil {
		t.Fatal("review query failure was reported as not_requested")
	}
}

func TestProjectTaskNextStepPriority(t *testing.T) {
	tests := []struct {
		name      string
		progress  map[string]any
		recovery  string
		hasSource bool
		want      string
	}{
		{"ongoing review", map[string]any{"execution_state": "blocked", "nodes": map[string]int{"parked": 1}}, "review_running", false, "wait for the current review receipt"},
		{"blocked before review", map[string]any{"execution_state": "blocked", "nodes": map[string]int{"parked": 1}}, "ready", true, "inspect the parked node result before deciding whether to continue"},
		{"verified source", map[string]any{}, "owner_repair", true, "check the issue and request only the indicated correction"},
		{"approval before running", map[string]any{"execution_state": "running"}, "approval_pending", false, "inspect the existing approval or action receipt before taking another action"},
		{"running before ready", map[string]any{"execution_state": "running"}, "ready", true, "wait for current Run nodes and verify their receipts"},
		{"waiting before ready", map[string]any{"execution_state": "waiting"}, "ready", true, "resolve the current Run node waiting condition"},
		{"conflict before ready", map[string]any{"run_state": "conflict"}, "ready", true, "reconcile task and execution Run bindings"},
		{"only ready recommends completion", map[string]any{}, "ready", false, "request completion after verifying acceptance"},
		{"gap does not recommend completion", map[string]any{}, "evidence_missing", false, "inspect acceptance and repair requirements"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := projectTaskAdvice(tc.progress, tc.recovery, tc.hasSource); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProjectCompletedAdvice(t *testing.T) {
	for _, tc := range []struct {
		state   string
		pending bool
		want    string
	}{
		{"completed", false, "project_archive_task"}, {"archived", false, "none"}, {"cancelled", false, "none"}, {"completed", true, "inspect_action"},
	} {
		got, _ := projectTaskAdvice(map[string]any{"pending_action": tc.pending, "execution_state": "task_finished"}, tc.state, false)
		if got != tc.want {
			t.Errorf("%+v got %s", tc, got)
		}
	}
}
