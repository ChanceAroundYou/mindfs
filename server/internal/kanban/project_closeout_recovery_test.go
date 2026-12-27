package kanban

import (
	"context"
	"encoding/json"
	"testing"
	"time"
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

func TestProjectInterruptedCompletionReconciliation(t *testing.T) {
	for _, mode := range []string{"settled", "claimed", "unknown", "no_effect"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newLCCloseout(t)
			f.approve(t, f.request(t, "record_acceptance", lcEvidence("result.txt"), true))
			a := claimResume(t, f.life, f.request(t, "complete_task", map[string]any{"summary": "verified"}, true))
			if mode != "no_effect" {
				result, err := f.svc.ResumeApprovedProjectAction(ctx, a)
				must(t, err, "execute")
				if mode != "settled" {
					_, err = f.store.db.ExecContext(ctx, "UPDATE project_task_cutover_claims SET state=?,evidence_json='',run_id='' WHERE effect_id=?", mode, result.ActionID)
					must(t, err, "crash before settlement")
				}
			}
			_, err := f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, err, "interrupt")
			old, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read")
			if old.Status != PendingAskStatusExecutionUnknown {
				t.Fatalf("not unknown: %s", old.Status)
			}
			if err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, "wrong"); err == nil {
				t.Fatal("wrong owner")
			}
			err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID)
			after, readErr := f.life.GetTaskApproval(ctx, a.ID)
			must(t, readErr, "read")
			if mode == "no_effect" {
				task, readErr := f.store.GetTask(ctx, a.TaskID)
				must(t, readErr, "task")
				if err == nil || after.Status != PendingAskStatusExecutionUnknown || task.Status == StatusSuccess {
					t.Fatalf("executed without receipt: %s %v", after.Status, err)
				}
				return
			}
			if err != nil || after.Status != PendingAskStatusExecuted || after.ExecutionClaimToken != a.ExecutionClaimToken || after.ExecutionResult["action_id"] != a.ActionPayload["action_id"] {
				t.Fatalf("status %s: %v", after.Status, err)
			}
		})
	}
}

func TestProjectCloseoutEffectRecovery(t *testing.T) {
	for _, kind := range []string{"record_acceptance", "archive_task", "request_repair", "schedule_check"} {
		t.Run(kind, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			args := lcEvidence("result.txt")
			if kind == "archive_task" {
				f.approve(t, f.request(t, "record_acceptance", args, true))
				f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "done"}, true))
				args = nil
			}
			if kind == "schedule_check" {
				args = map[string]any{"at": time.Now().Add(time.Hour).Format(time.RFC3339), "reason": "check"}
			}
			if kind == "request_repair" {
				args = map[string]any{"node_run_id": "node-closeout", "instruction": "fix result"}
				f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, f.tasks["task-a"]): {done: make(chan struct{})}}
				defer func() { f.svc.workflowDrives = nil }()
			}
			a := claimResume(t, f.life, f.request(t, kind, args, true))
			result, e := f.svc.ResumeApprovedProjectAction(ctx, a)
			must(t, e, "settled")
			_, e = f.store.db.ExecContext(ctx, "UPDATE project_task_cutover_claims SET state='claimed',evidence_json='',run_id='' WHERE effect_id=?", result.ActionID)
			must(t, e, "crash before settlement")
			_, e = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, e, "interrupt")
			old, e := f.life.GetTaskApproval(ctx, a.ID)
			must(t, e, "old")
			must(t, f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID), "recover")
			after, e := f.life.GetTaskApproval(ctx, a.ID)
			must(t, e, "after")
			if after.Status != PendingAskStatusExecuted || after.ExecutionResult["action_id"] != result.ActionID {
				t.Fatal("receipt not recovered")
			}
		})
	}
}
