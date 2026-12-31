package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestProjectReviewInterruptedBeforeLaunch(t *testing.T) {
	for _, mode := range []string{"pre-claim", "post-claim"} {
		t.Run(mode, func(t *testing.T) {
			f := recoveryFixture(t, "unknown", lostReviewReason, true)
			ctx := t.Context()
			args := map[string]any{"reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}, "delivery_files": []string{"result.txt"}}
			a := claimResume(t, f.life, f.request(t, "review", args, true))
			if mode == "post-claim" {
				f.svc.mu.Lock()
				agent := f.svc.routerAgent
				f.svc.mu.Unlock()
				f.svc.SetRouterAgent(nil)
				if _, err := f.svc.ResumeApprovedProjectAction(ctx, a); err == nil {
					t.Fatal("missing reviewer accepted")
				}
				f.svc.SetRouterAgent(agent)
				var count int
				must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM project_task_cutover_claims WHERE effect_id=?", a.ActionPayload["action_id"]).Scan(&count), "claim")
				if count != 1 {
					t.Fatal("missing original claim")
				}
			}
			_, err := f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, err, "interrupt")
			old, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read old")
			key := a.RootID + "\x00" + a.ActionPayload["action_id"].(string)
			runningProjectDeliveryReviews.Store(key, struct{}{})
			err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID)
			runningProjectDeliveryReviews.Delete(key)
			if err == nil {
				t.Fatal("active review released")
			}
			if mode == "post-claim" {
				_, err = f.store.db.ExecContext(ctx, "UPDATE project_task_cutover_claims SET generation=generation+1 WHERE effect_id=?", a.ActionPayload["action_id"])
				must(t, err, "simulate mismatched generation")
				if err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID); err == nil {
					t.Fatal("wrong generation released")
				}
				_, err = f.store.db.ExecContext(ctx, "UPDATE project_task_cutover_claims SET generation=generation-1 WHERE effect_id=?", a.ActionPayload["action_id"])
				must(t, err, "restore generation")
			}
			for _, change := range []string{"engine='conversation'", "runflow_id='different'"} {
				_, err = f.store.db.ExecContext(ctx, "UPDATE task_execution_engines SET "+change+" WHERE task_id=?", a.TaskID)
				must(t, err, "simulate changed run")
				if err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID); err == nil {
					t.Fatal("released wrong run")
				}
				_, err = f.store.db.ExecContext(ctx, "UPDATE task_execution_engines SET engine=?,runflow_id=? WHERE task_id=?", EngineWorkflow, f.runID, a.TaskID)
				must(t, err, "restore run")
			}
			must(t, f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID), "reconcile pre-launch")
			after, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read settled")
			if after.Status != "failed" || after.ExecutionClaimToken != a.ExecutionClaimToken {
				t.Fatalf("wrong settlement %s", after.Status)
			}
			var n int
			must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM project_delivery_reviews WHERE action_id=?", a.ActionPayload["action_id"]).Scan(&n), "no launch")
			if n != 0 {
				t.Fatal("fabricated review")
			}
			snap, err := loadProjectActionSnapshot(ctx, f.store, a.DecisionID)
			must(t, err, "old snapshot")
			var proposal projectCloseoutProposal
			must(t, json.Unmarshal([]byte(snap.Payload), &proposal), "original proposal")
			var stamp projectReviewSnapshot
			must(t, json.Unmarshal([]byte(proposal.Stamp), &stamp), "original stamp")
			// Simulate the original process resuming after the other process settled the attempt.
			err = f.svc.startProjectDeliveryReview(ctx, a.RootID, a.TaskID, f.runID, proposal.actionID(), *proposal.Args.Reviewer, stamp.Baseline, &a, "")
			if !errors.Is(err, ErrPendingAskNotOpen) {
				t.Fatalf("late launch crossed recovery: %v", err)
			}
			if _, err := f.svc.ResumeApprovedProjectAction(ctx, a); err == nil {
				t.Fatal("replayed old approval")
			}
			state, err := f.store.ProjectCutover().ResolveTask(ctx, a.RootID, a.TaskID)
			must(t, err, "cutover")
			if state.UnresolvedClaims != 0 {
				t.Fatal("claim still blocking")
			}
			if next := f.request(t, "review", args, true); next.ID == a.ID {
				t.Fatal("old approval reused")
			}
		})
	}
}

func TestProjectOwnerReviewLaunchFailureDoesNotBlock(t *testing.T) {
	f := recoveryFixture(t, "unknown", lostReviewReason, true)
	ctx, id := t.Context(), f.tasks["task-a"]
	user := f.svc.ApprovalUser()
	must(t, f.svc.SetProjectDialogActionPilot(nil), "clear temporary pilot")
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
	must(t, err, "resolve")
	_, err = f.svc.BindProjectTask(ctx, f.rootID, id, state.Generation, user)
	must(t, err, "bind owner")
	f.svc.SetApprovalCreator(nil)
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_review" {
				continue
			}
			f.svc.mu.Lock()
			agent := f.svc.routerAgent
			f.svc.mu.Unlock()
			turn, ok := ProjectContextTurnFromContext(ctx)
			if !ok {
				return errors.New("missing turn")
			}
			version := turn.AuthorizationVersion()
			f.svc.SetRouterAgent(nil)
			defer f.svc.SetRouterAgent(agent)
			_, err := lcInvokeActionTool(ctx, tool, map[string]any{"task_id": id, "run_id": f.runID, "action_seq": 0,
				"reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}, "delivery_files": []string{"result.txt"}})
			if err == nil {
				return errors.New("unavailable reviewer succeeded")
			}
			if turn.AuthorizationVersion() != version+1 {
				return errors.New("failed launch blocked remaining owner turn")
			}
			return nil
		}
		return errors.New("missing project_review")
	}
	f.postAndServe(t, "review-not-started", "核实当前交付")
	var status, actor string
	must(t, f.store.db.QueryRowContext(ctx, "SELECT status,decided_by FROM pending_asks WHERE task_id=? AND action_kind='project.review'", id).Scan(&status, &actor), "owner action")
	state, err = f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
	must(t, err, "resolve after failure")
	if status != "failed" || actor != string(PendingAskActorController) || state.UnresolvedClaims != 0 {
		t.Fatalf("status=%s actor=%s unresolved=%d", status, actor, state.UnresolvedClaims)
	}
}
