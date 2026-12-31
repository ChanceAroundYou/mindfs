package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func recoveryFixture(t *testing.T, status, detail string, scoped bool) *lcCloseoutFixture {
	t.Helper()
	f := newLCCloseout(t)
	ctx := t.Context()
	id := f.tasks["task-a"]
	dir := f.store.root.RootPath
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: dir, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	for _, args := range [][]string{{"init"}, {"add", "-A"}, {"-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-m", "fixture"}} {
		must(t, exec.Command("git", append([]string{"-C", dir}, args...)...).Run(), "fixture git")
	}
	f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
	sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	args := projectCloseoutArgs{TaskID: id, RunID: f.runID, Reviewer: &sel}
	if scoped {
		args.DeliveryFiles = []string{"result.txt"}
	}
	_, _, raw, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "review", args)
	must(t, err, "review stamp")
	var stamp projectReviewSnapshot
	must(t, json.Unmarshal([]byte(raw), &stamp), "stamp")
	base, _ := json.Marshal(stamp.Baseline)
	selection, _ := json.Marshal(sel)
	must(t, projectReviewSchema(ctx, f.store), "review schema")
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at,error) VALUES('review-original',?,?,?,?,?,?,?,'now',?)`, id, f.runID, status, string(selection), string(base), stamp.Revision, stamp.Graph, detail)
	must(t, err, "simulate review result")
	return f
}

func inspectRecovery(t *testing.T, f *lcCloseoutFixture, want string, count int, action any) {
	t.Helper()
	wantAction, _ := action.(string)
	workbench := f.svc.TaskAcceptanceRecovery(t.Context(), f.rootID, f.tasks["task-a"])
	if workbench == nil || workbench.State != want || workbench.RunID != f.runID || workbench.TaskID != f.tasks["task-a"] || workbench.ActionID != wantAction {
		t.Errorf("workbench=%+v, want %s action %v", workbench, want, action)
	}
	var review, acceptance map[string]any
	f.seq++
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			for _, view := range []string{"review", "acceptance"} {
				b, _ := json.Marshal(map[string]string{"task": f.tasks["task-a"], "view": view})
				raw, err := tool.Handler(ctx, b)
				if err != nil {
					return err
				}
				dest := &review
				if view == "acceptance" {
					dest = &acceptance
				}
				if err = json.Unmarshal([]byte(raw), dest); err != nil {
					return err
				}
			}
			return nil
		}
		return fmt.Errorf("missing project_inspect")
	}
	f.postAndServe(t, fmt.Sprintf("inspect-%d", f.seq), "检查收尾")
	r, _ := review["review"].(map[string]any)
	rec, _ := review["recovery"].(map[string]any)
	other, _ := acceptance["recovery"].(map[string]any)
	if other["state"] != want || other["action_id"] != action || other["run_id"] != f.runID {
		t.Errorf("acceptance recovery=%v; want %s for %v", other, want, action)
	}
	items, ok := acceptance["items"].([]any)
	t.Logf("status=%v ready=%v gap=%v acceptance=%d recovery=%v", r["status"], review["completion_ready"], review["completion_gap"], len(items), rec)
	if !ok || len(items) != count || rec["state"] != want || rec["task_id"] != f.tasks["task-a"] || rec["run_id"] != f.runID || rec["action_id"] != action {
		t.Errorf("expected %s, action %v, %d items", want, action, count)
	}
	ready := want == "auto_register" || want == "ready"
	gap, _ := review["completion_gap"].(string)
	if review["completion_ready"] != ready || (strings.TrimSpace(gap) == "") != ready {
		t.Errorf("wrong readiness for %s", want)
	}
}

func TestProjectAcceptanceRecovery(t *testing.T) {
	t.Run("findings", func(t *testing.T) {
		// Historical receipt, independent of current parser behavior.
		f := recoveryFixture(t, "failed", "复核输出不是 JSON: json: cannot unmarshal object into Go struct field .findings of type string", true)
		inspectRecovery(t, f, "review_invalid_output", 0, "review-original")
	})
	t.Run("verdict", func(t *testing.T) {
		f := recoveryFixture(t, "failed", "review did not pass", true)
		inspectRecovery(t, f, "review_not_passed", 0, "review-original")
	})
	t.Run("unknown", func(t *testing.T) {
		f := recoveryFixture(t, "unknown", lostReviewReason, true)
		ask := f.request(t, "review", map[string]any{"reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}, "delivery_files": []string{"result.txt"}}, true)
		if ask.Status != PendingAskStatusPending {
			t.Fatalf("new review was not submitted through the ordinary authorization path: %s", ask.Status)
		}
		inspectRecovery(t, f, "approval_pending", 0, ask.ActionPayload["action_id"])
	})
	t.Run("timeout", func(t *testing.T) {
		f := recoveryFixture(t, "failed", context.DeadlineExceeded.Error(), true)
		inspectRecovery(t, f, "review_timeout", 0, "review-original")
		args := map[string]any{"reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}, "delivery_files": []string{"result.txt"}, "retry_of": "another"}
		f.request(t, "review", args, false)
		args["retry_of"] = "review-original"
		args["reviewer"] = RouterSelection{Agent: "codex", Model: "other", Effort: "high"}
		f.request(t, "review", args, false)
		args["reviewer"] = RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
		ask := f.request(t, "review", args, true)
		if !strings.Contains(ask.ActionSummary, "review-original") || ask.Status != PendingAskStatusPending {
			t.Fatalf("unconfirmed retry: %s %s", ask.Status, ask.ActionSummary)
		}
		action := ask.ActionPayload["action_id"]
		inspectRecovery(t, f, "approval_pending", 0, action)
		ctx := t.Context()
		snap, err := loadProjectActionSnapshot(ctx, f.store, ask.DecisionID)
		must(t, err, "retry snapshot")
		if routineProjectAction(ProjectActionIntent{PilotExpiresNS: -1, Scope: "review", TaskID: ask.TaskID}, snap) {
			t.Fatal("owner policy could auto-confirm retry")
		}
		f.request(t, "review", args, false)
		claim := claimResume(t, f.life, ask)
		_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "lost response")
		must(t, err, "simulate interruption")
		inspectRecovery(t, f, "action_unknown", 0, action)
		f.request(t, "review", args, false)
		if _, err := f.svc.ResumeApprovedProjectAction(ctx, claim); err == nil {
			t.Fatal("replayed an uncertain retry")
		}
		old, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, ask.TaskID, f.runID)
		must(t, err, "review unchanged")
		if old.ActionID != "review-original" {
			t.Fatalf("unexpected launch: %s", old.ActionID)
		}
	})
	t.Run("registration_and_receipt", func(t *testing.T) {
		f := recoveryFixture(t, "passed", "", true)
		ctx := t.Context()
		inspectRecovery(t, f, "auto_register", 0, "review-original")
		a := f.request(t, "complete_task", map[string]any{"summary": "verified"}, true)
		action := a.ActionPayload["action_id"]
		inspectRecovery(t, f, "approval_pending", 0, action)
		a = claimResume(t, f.life, a)
		_, err := f.svc.ResumeApprovedProjectAction(ctx, a)
		must(t, err, "execute completion")
		_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
		must(t, err, "lost receipt")
		inspectRecovery(t, f, "completion_applied", 1, action)
		old, err := f.life.GetTaskApproval(ctx, a.ID)
		must(t, err, "read")
		if old.Status != PendingAskStatusExecutionUnknown {
			t.Fatal("inspect mutated receipt")
		}
		must(t, f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID), "original receipt")
		inspectRecovery(t, f, "completed", 1, nil)
		f.approve(t, f.request(t, "archive_task", nil, true))
		inspectRecovery(t, f, "archived", 1, nil)
	})
}

func TestProjectRecoveryGuards(t *testing.T) {
	for _, tc := range []struct{ state, status string }{
		{"review_running", "running"}, {"review_unknown", "unknown"}, {"review_failed", "failed"},
		{"review_stale", "passed"}, {"scope_conflict", "passed"}, {"evidence_missing", "passed"},
		{"ready", "passed"}, {"completion_unknown", "passed"}, {"action_running", "passed"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			f := recoveryFixture(t, tc.status, "", tc.state != "evidence_missing")
			ctx := t.Context()
			id := f.tasks["task-a"]
			var action any = "review-original"
			count := 0
			switch tc.state {
			case "review_running":
				key := f.rootID + "\x00review-original"
				runningProjectDeliveryReviews.Store(key, struct{}{})
				defer runningProjectDeliveryReviews.Delete(key)
			case "review_stale":
				_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE run_id=?", f.runID)
				must(t, err, "change attempt")
			case "scope_conflict", "ready":
				name := "result.txt"
				if tc.state == "scope_conflict" {
					name = "outside.txt"
				}
				_, err := f.store.ReplaceAcceptanceItems(ctx, id, f.runID, []AcceptanceItemInput{{Text: "existing", EvidenceClass: AcceptanceArtifact, EvidenceRef: name}})
				must(t, err, "manual evidence")
				count = 1
			case "completion_unknown", "action_running":
				a := claimResume(t, f.life, f.request(t, "complete_task", map[string]any{"summary": "verified"}, true))
				action = a.ActionPayload["action_id"]
				if tc.state == "completion_unknown" {
					_, err := f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "no receipt")
					must(t, err, "lost response")
				}
			}
			inspectRecovery(t, f, tc.state, count, action)
		})
	}
}

func TestProjectRecoveryReadOnlyAndMismatch(t *testing.T) {
	ctx := t.Context()
	f := recoveryFixture(t, "running", "", true)
	id := f.tasks["task-a"]
	view := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id)
	if view == nil || view.State != "review_unknown" {
		t.Fatalf("lost review owner: %+v", view)
	}
	var status string
	must(t, f.store.db.QueryRowContext(ctx, "SELECT status FROM project_delivery_reviews WHERE action_id='review-original'").Scan(&status), "review status")
	if status != "running" {
		t.Fatal("workbench mutated review")
	}
	_, err := f.store.db.ExecContext(ctx, "UPDATE project_delivery_reviews SET status='passed' WHERE action_id='review-original'")
	must(t, err, "simulate pass")
	a := claimResume(t, f.life, f.request(t, "complete_task", map[string]any{"summary": "verified"}, true))
	_, err = f.svc.ResumeApprovedProjectAction(ctx, a)
	must(t, err, "execute")
	_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
	must(t, err, "interrupt")
	_, err = f.store.db.ExecContext(ctx, "UPDATE task_completion SET decision_id='other' WHERE task_id=?", id)
	must(t, err, "different receipt")
	inspectRecovery(t, f, "completion_unknown", 1, a.ActionPayload["action_id"])
	_, err = f.store.db.ExecContext(ctx, "UPDATE pending_asks SET action_payload_json='{}' WHERE id=?", a.ID)
	must(t, err, "mismatch")
	if v := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id); v == nil || v.State != "unavailable" || v.ActionID != "" {
		t.Fatalf("mismatched card: %+v", v)
	}
}

func TestProjectRecoveryProcessedIsNotVerdict(t *testing.T) {
	f := recoveryFixture(t, "failed", "context deadline exceeded", true)
	ctx := t.Context()
	id := f.tasks["task-a"]
	args := map[string]any{"reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}, "delivery_files": []string{"result.txt"}, "retry_of": "review-original"}
	ask := claimResume(t, f.life, f.request(t, "review", args, true))
	action := ask.ActionPayload["action_id"].(string)
	// Simulate a processed launch followed by an asynchronous failure, with no provider call.
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at,error)
 SELECT ?,task_id,run_id,'failed',selection_json,baseline_json,run_revision,graph_hash,'later','复核输出不是 JSON: invalid findings' FROM project_delivery_reviews WHERE action_id='review-original'`, action)
	must(t, err, "review result")
	_, err = f.life.CompleteTaskApprovalExecution(ctx, ask.ID, PendingAskExecutionCompletion{ClaimToken: ask.ExecutionClaimToken, Succeeded: true, Result: map[string]any{"processed": true, "run_id": f.runID, "action_id": action}})
	must(t, err, "processed launch")
	inspectRecovery(t, f, "review_invalid_output", 0, action)
	f.request(t, "review", args, false) // superseded action
	card, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	if card.Status != StatusPending || card.LastError != "" {
		t.Fatalf("changed task %q %q", card.Status, card.LastError)
	}
	rows := f.store.ProjectReviewSummaries(ctx, []string{id})
	if len(rows) != 1 || rows[id] == nil || rows[id].State != "review_invalid_output" || rows[id].RunID != f.runID {
		t.Fatalf("wrong current review: %+v", rows[id])
	}
	_, err = f.store.db.ExecContext(ctx, "UPDATE task_execution_engines SET runflow_id='new-run' WHERE task_id=?", id)
	must(t, err, "change run")
	if len(f.store.ProjectReviewSummaries(ctx, []string{id})) != 0 {
		t.Fatal("projected historical review onto new Run")
	}
}

func TestProjectReviewReissueAfterUnknownOrFailure(t *testing.T) {
	for _, tc := range []struct{ name, status, reason string }{
		{"lost contact", "unknown", lostReviewReason},
		{"legacy restart", "unknown", "review outcome unknown after restart; inspect its session and request a new approved review"},
		{"timeout", "failed", "context deadline exceeded"},
		{"provider", "failed", "router provider connection failed"},
		{"invalid output", "failed", "project review: expected one JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := recoveryFixture(t, tc.status, tc.reason, true)
			ctx := t.Context()
			task, run, stamp, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "review", projectCloseoutArgs{
				TaskID: f.tasks["task-a"], RunID: f.runID,
				Reviewer:      &RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"},
				DeliveryFiles: []string{"result.txt"},
			})
			must(t, err, "snapshot")
			if run == nil || task.ID != f.tasks["task-a"] {
				t.Fatal("fixture lost its current run")
			}
			reply, err := projectPriorReview(ctx, f.svc, f.rootID, projectCloseoutArgs{
				TaskID: f.tasks["task-a"], RunID: f.runID,
				Reviewer:      &RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"},
				DeliveryFiles: []string{"result.txt"},
			}, stamp)
			if err != nil || reply != "" {
				t.Fatalf("explicit new review rejected: %q %v", reply, err)
			}
			var status, detail string
			must(t, f.store.db.QueryRowContext(ctx, "SELECT status,error FROM project_delivery_reviews WHERE action_id='review-original'").Scan(&status, &detail), "old receipt")
			if status != tc.status || detail != tc.reason {
				t.Fatalf("old receipt changed: %s %q", status, detail)
			}
		})
	}
	t.Run("unknown with live owner still waits", func(t *testing.T) {
		f := recoveryFixture(t, "unknown", lostReviewReason, true)
		key := f.rootID + "\x00review-original"
		runningProjectDeliveryReviews.Store(key, struct{}{})
		defer runningProjectDeliveryReviews.Delete(key)
		args := projectCloseoutArgs{TaskID: f.tasks["task-a"], RunID: f.runID, Reviewer: &RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}, DeliveryFiles: []string{"result.txt"}}
		_, _, stamp, err := checkProjectCloseout(t.Context(), f.svc, f.store, f.rootID, "review", args)
		must(t, err, "snapshot")
		reply, err := projectPriorReview(t.Context(), f.svc, f.rootID, args, stamp)
		if err != nil || !strings.Contains(reply, `"state":"review_running"`) {
			t.Fatalf("in-flight review was not protected: %q %v", reply, err)
		}
	})
}
