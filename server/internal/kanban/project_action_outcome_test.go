package kanban

import (
	"errors"
	"testing"
)

func TestProjectRepairRollbackAndCommit(t *testing.T) {
	for _, mode := range []string{"rollback", "committed", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, f.tasks["task-a"]): {done: make(chan struct{})}}
			defer func() { f.svc.workflowDrives = nil }()
			a := claimResume(t, f.life, f.request(t, "request_repair", map[string]any{"node_run_id": "node-closeout", "instruction": "handoff only"}, true))
			if mode == "rollback" {
				_, err := f.store.db.ExecContext(ctx, `CREATE TRIGGER no_effect BEFORE INSERT ON task_events WHEN NEW.type='project_effect' BEGIN SELECT RAISE(ABORT,'rejected'); END`)
				must(t, err, "reject transaction")
			}
			if mode != "interrupted" {
				result, err := f.svc.ResumeApprovedProjectAction(ctx, a)
				if mode == "rollback" {
					if !errors.Is(err, ErrProjectActionSubmitUnknown) {
						t.Fatalf("expected original dispatch error before receipt reconciliation, got %v", err)
					}
				} else {
					must(t, err, "requeue")
					_, err = f.store.db.ExecContext(ctx, "UPDATE project_task_cutover_claims SET state='unknown',evidence_json='',run_id='' WHERE effect_id=?", result.ActionID)
					must(t, err, "interrupt")
				}
			}
			_, err := f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, err, "interrupt")
			old, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "old")
			must(t, f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID), "reconcile")
			got, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "result")
			want := PendingAskStatusFailed
			if mode == "committed" {
				want = PendingAskStatusExecuted
			}
			if got.Status != want {
				t.Fatalf("settled %s want %s", got.Status, want)
			}
			var active int
			must(t, f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM project_task_cutover_claims WHERE effect_id=? AND state<>'resolved'", a.ActionPayload["action_id"]).Scan(&active), "claim")
			if active != 0 {
				t.Fatal("unsettled claim")
			}
		})
	}
}

func TestProjectEditReceiptAndPolicy(t *testing.T) {
	for _, mode := range []string{"rollback", "committed", "no_receipt"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newLCCloseout(t)
			_, err := f.store.db.Exec("UPDATE runflow_nodes SET status='running',session_key='active',agent='codex' WHERE id='node-closeout'")
			must(t, err, "active")
			effort := "high"
			c := projectRunControl{Mode: "edit", Revision: 1, Reason: "prepare next attempt", NodeID: "build", Profile: &projectRunProfile{Effort: &effort}}
			ask := f.request(t, "control_run", map[string]any{"control": c}, true)
			snap, err := loadProjectActionSnapshot(ctx, f.store, ask.DecisionID)
			must(t, err, "snapshot")
			if !routineProjectAction(ProjectActionIntent{TaskID: ask.TaskID, PilotExpiresNS: -1, Scope: "control_run"}, snap) || routineProjectAction(ProjectActionIntent{TaskID: ask.TaskID, PilotExpiresNS: 1, Scope: "control_run"}, snap) {
				t.Fatal("profile policy changed graph approval")
			}
			a := claimResume(t, f.life, ask)
			if mode == "rollback" {
				_, err = f.store.db.Exec(`CREATE TRIGGER block_edit BEFORE UPDATE ON runflows BEGIN SELECT RAISE(ABORT,'rollback'); END`)
				must(t, err, "refuse edit")
			}
			result, err := f.svc.ResumeApprovedProjectAction(ctx, a)
			if mode != "rollback" {
				must(t, err, "edit")
				if mode == "committed" {
					_, err = f.store.db.Exec("UPDATE project_task_cutover_claims SET state='unknown',evidence_json='',run_id='' WHERE effect_id=?", result.ActionID)
				} else {
					_, err = f.store.db.Exec("UPDATE task_events SET payload_json='{}' WHERE id=?", "project-effect:"+result.ActionID)
				}
				must(t, err, "inject interruption")
			} else if err == nil {
				t.Fatal("failed edit succeeded")
			}
			_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, err, "interrupt")
			old, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read")
			err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID)
			after, readErr := f.life.GetTaskApproval(ctx, a.ID)
			must(t, readErr, "read back")
			want, rev := PendingAskStatusExecuted, 2
			if mode == "rollback" {
				want, rev = PendingAskStatusFailed, 1
			}
			if mode == "no_receipt" {
				want = PendingAskStatusExecutionUnknown
			}
			if after.Status != want || (err != nil) != (mode == "no_receipt") {
				t.Fatalf("outcome %s want %s: %v", after.Status, want, err)
			}
			run, err := f.store.RunflowByID(ctx, f.runID)
			must(t, err, "run")
			if run.Revision != rev {
				t.Fatalf("unexpected revision %d", run.Revision)
			}
		})
	}
}

func TestLegacyControlIsNeverAssumedRolledBack(t *testing.T) {
	c := &projectRunControl{Mode: "edit"}
	p := projectCloseoutProposal{Kind: "control_run", Args: projectCloseoutArgs{Control: c}}
	if atomicProjectOperation(p) {
		t.Fatal("legacy edits lack guaranteed receipts")
	}
	p.Kind = "request_repair"
	if atomicProjectOperation(p) {
		t.Fatal("legacy repair lacks receipt guarantee")
	}
}
