package kanban

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectReviewMissingRealDeliveryAndAvailability(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("worker")
	graph.Completion = &CompletionContract{MaxRepairs: 1}
	store, svc, run, root := newWorkflowCommentFixture(t, "real-evidence-task", "real-evidence-run", graph)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root.RootPath}, args...)...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", b, err)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root.RootPath, "result.txt"), []byte("delivery"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root.RootPath, ".gitignore"), []byte("/*\n!result.txt\n!.gitignore\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "result.txt", ".gitignore")
	git("commit", "-m", "delivery")
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "session")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, map[string]any{"summary": "delivery"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	row, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
		if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`)); err != nil {
			t.Error(err)
		}
		return `{"verdict":"uncertain","findings":[],"missing":["运行记录缺失"],"evidence_missing":["运行记录缺失"]}`
	}})
	baseline, err := CaptureProjectDeliveryBaseline(ctx, root.RootPath)
	if err != nil {
		t.Fatal(err)
	}
	selection := RouterSelection{Agent: "codex", Model: "test", Effort: "high"}
	if err = svc.StartProjectDeliveryReview(ctx, root.ID, run.TaskID, run.ID, "review-real", selection, baseline); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		review, e := svc.ProjectDeliveryReviewStatus(ctx, root.ID, run.TaskID, run.ID)
		if e != nil {
			t.Fatal(e)
		}
		if review.Status != "running" {
			if review.Status != "failed" {
				t.Fatalf("review: %+v", review)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	run, _, err = svc.runflowForTask(ctx, store, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	src := projectRepairSource{Kind: "review_missing", ID: "review-real"}
	if !projectReviewMissingAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("verified source not available")
	}
	turn := &ProjectContextTurn{RootID: root.ID, holder: &RouterService{service: svc}}
	inspect := func() map[string]any {
		t.Helper()
		out := map[string]any{}
		_, e := projectTurnEvidence(ctx, turn, store, "review", run.TaskID, 0, out)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	if _, ok := inspect()["repair_source"]; !ok {
		t.Fatal("inspect did not expose available source")
	}
	file := filepath.Join(root.RootPath, "result.txt")
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if projectReviewMissingAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("changed baseline still available")
	}
	if _, ok := inspect()["repair_source"]; ok {
		t.Fatal("inspect exposed stale baseline")
	}
	if err := os.WriteFile(file, []byte("delivery"), 0600); err != nil {
		t.Fatal(err)
	}
	// A subsequent running review makes the previous source unavailable immediately.
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) SELECT 'next',task_id,run_id,'running',selection_json,baseline_json,run_revision,graph_hash,updated_at FROM project_delivery_reviews WHERE action_id='review-real'`)
	if err != nil {
		t.Fatal(err)
	}
	if projectReviewMissingAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("stale source accepted while review running")
	}
	if _, ok := inspect()["repair_source"]; ok {
		t.Fatal("running review exposed stale source")
	}
	// Finish the new review as failed without a supplement record: old source stays invalid.
	_, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET status='failed',updated_at=? WHERE action_id='next'`, time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	if projectReviewMissingAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("superseded source accepted")
	}
	// Return the synthetic later review to another run; dispatch the source
	// actually created by the independent review above.
	_, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET run_id='other-run' WHERE action_id='next'`)
	if err != nil {
		t.Fatal(err)
	}
	// The configured defect budget is exhausted; this source must still
	// permit a single evidence-only dispatch without reopening defect repairs.
	_, err = store.db.ExecContext(ctx, `INSERT INTO task_completion(task_id,run_id,status,repairs_used,updated_at) VALUES(?,?,?,?,?)`, run.TaskID, run.ID, CompletionStatusBlocked, 99, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = guardProjectRepairBudgetTx(ctx, tx, run); err == nil {
		t.Fatal("defect budget reopened")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	verified, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &src)
	if err != nil {
		t.Fatal(err)
	}
	if err = preflightProjectRepairFact(verified, store, run, row, &src); err != nil {
		t.Fatalf("supplement preflight: %v", err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	verified = context.WithValue(verified, projectRepairSourceKey{}, src)
	row, err = svc.requestProjectRepair(verified, root.ID, run.TaskID, run.ID, row.ID, "仅补证：补充运行记录")
	if err != nil {
		t.Fatalf("supplement dispatch: %v", err)
	}
	if projectReviewMissingAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("consumed source still available")
	}
	if _, ok := inspect()["repair_source"]; ok {
		t.Fatal("inspect exposed consumed source")
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, map[string]any{"summary": "supplemented logs"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	run, _, err = svc.runflowForTask(ctx, store, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	row, err = store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	secondAt := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) SELECT 'review-second',task_id,run_id,'failed',selection_json,baseline_json,?,?,? FROM project_delivery_reviews WHERE action_id='review-real'`, run.Revision, run.GraphHash, secondAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET run_revision=?,graph_hash=? WHERE action_id='review-second'`, run.Revision, run.GraphHash); err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_review_evidence_missing(action_id,task_id,run_id,missing_json,created_at) VALUES('review-second',?,?,?,?)`, run.TaskID, run.ID, `["验收记录缺失"]`, secondAt)
	if err != nil {
		t.Fatal(err)
	}
	secondSource := projectRepairSource{Kind: "review_missing", ID: "review-second"}
	verifiedSecond, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &secondSource)
	if err != nil {
		t.Fatalf("verify second evidence gap: %v", err)
	}
	if !projectReviewMissingAvailable(verifiedSecond, svc, store, task, run, secondSource) {
		t.Fatal("new evidence gap after first supplement was not available")
	}
	if err = preflightProjectRepairFact(verifiedSecond, store, run, row, &secondSource); err != nil {
		t.Fatalf("second supplement preflight: %v", err)
	}
	verifiedSecond = context.WithValue(verifiedSecond, projectRepairSourceKey{}, secondSource)
	tx, err = store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = guardProjectRepairFactTx(verifiedSecond, tx, run, row, time.Now().UTC()); err != nil {
		_ = tx.Rollback()
		t.Fatalf("second supplement transaction guard: %v", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.requestProjectRepair(verifiedSecond, root.ID, run.TaskID, run.ID, row.ID, "仅补证：补充验收记录"); err != nil {
		t.Fatalf("second distinct supplement dispatch: %v", err)
	}
}
