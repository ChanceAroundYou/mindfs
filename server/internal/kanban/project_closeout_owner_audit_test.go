package kanban

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func auditMergedFixture(t *testing.T, supplement bool) *lcCloseoutFixture {
	t.Helper()
	f := ownerFixture(t, "context deadline exceeded")
	ctx, id, dir := t.Context(), f.tasks["task-a"], f.store.root.RootPath
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("checkout", "-b", "node-label")
	tieredGitCommit(t, dir, "main.go", "package labels\n\nfunc Label() string { return \"blue\" }\n")
	git("checkout", "task-delivery")
	git("merge", "--no-ff", "node-label", "-m", "Merge branch 'node-label'")
	merge := git("log", "--oneline", "-1")
	e, err := f.store.UpsertWorktreeEntry(ctx, WorktreeEntry{TaskID: id, WorktreeID: "node-label", Branch: "node-label", Path: filepath.Join(dir, ".worktree", "node-label"), RunflowNodeID: "node-closeout", State: WorktreeStateClosed, MergedCommit: merge})
	must(t, err, "closed registry")
	_, err = f.store.db.Exec("UPDATE runflows SET integration_branch='task-delivery' WHERE id=?", f.runID)
	must(t, err, "integration target")
	output := map[string]any{"outcome": "done", "worktree": workflowWorktreeOutput(WorkflowNodeWorktreeResult{Merged: true, Commit: merge})}
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: e.RunflowNodeID, RunID: f.runID, NodeID: "build", Status: RunflowNodeSuccess, WorktreePath: e.Path, WorktreeID: e.WorktreeID, WorktreeBranch: e.Branch, Output: output}), "node receipt")
	_, err = f.store.db.Exec("UPDATE project_delivery_reviews SET status='unknown',error=? WHERE action_id='review-a'", lostReviewReason)
	must(t, err, "historical unknown")
	if supplement {
		f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "supplement"), true))
	}
	tieredGitCommit(t, dir, "report.md", "go test ./labels -run TestLabel\nPASS TestLabel (blue)\nPASS TestContrast\n")
	f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
	reviewer := &codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
		for _, name := range []string{"main.go", "report.md", "notes.md"} {
			if _, err := req.Tools[0].Handler(ctx, json.RawMessage(fmt.Sprintf(`{"path":%q}`, name))); err != nil {
				t.Errorf("review read: %v", err)
			}
		}
		return `{"verdict":"pass","findings":["main.go returns blue, report.md confirms TestLabel and TestContrast, notes.md checked"],"missing":[]}`
	}}
	ask := f.request(t, "review", map[string]any{"reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}}, true)
	f.svc.SetRouterAgent(reviewer)
	defer f.svc.SetRouterAgent(f.agent)
	f.approve(t, ask)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		r, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
		must(t, err, "strict review")
		if r.Status == "passed" && r.ActionID == ask.ActionPayload["action_id"] {
			if _, active := runningProjectDeliveryReviews.Load(f.rootID + "\x00" + r.ActionID); !active {
				break
			}
		} else if r.Status != "running" {
			t.Fatalf("review: %+v", r)
		}
		if time.Now().After(deadline) {
			t.Fatalf("review: %+v", r)
		}
	}
	return f
}

func TestAuditUnknownThenPass(t *testing.T) {
	for _, supplement := range []bool{false, true} {
		t.Run(fmt.Sprint("supplement=", supplement), func(t *testing.T) {
			f := auditMergedFixture(t, supplement)
			h, e := ownerReviewHistory(t.Context(), f.store, f.tasks["task-a"], f.runID)
			if e != nil || len(h) != 2 || h[0].Status != "unknown" || h[1].Status != "passed" {
				t.Fatalf("bad setup %v", e)
			}
			fields := ownerFields(t, f, "complete")
			if !supplement {
				delete(fields, "owner_decision")
			} else {
				d := fields["owner_decision"].(*ownerDecision)
				d.Result = "PASS TestContrast"
				d.Disagreement = "上一轮没有结论，当前复核通过"
			}
			f.approve(t, f.request(t, "record_acceptance", fields, true))
			f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "verified"}, true))
		})
	}
}

func TestAuditUnknownReplacementGuards(t *testing.T) {
	for _, mode := range []string{"active", "current_active", "findings", "running", "current_unknown", "scope", "reads", "stale"} {
		t.Run(mode, func(t *testing.T) {
			f := auditMergedFixture(t, true)
			ctx, id := t.Context(), f.tasks["task-a"]
			switch mode {
			case "active":
				key := f.rootID + "\x00review-a"
				runningProjectDeliveryReviews.Store(key, struct{}{})
				t.Cleanup(func() { runningProjectDeliveryReviews.Delete(key) })
				task, err := readAcceptanceTask(t.Context(), f.store, f.tasks["task-a"])
				must(t, err, "task")
				run, _, err := f.svc.runflowForTask(t.Context(), f.store, task.ID)
				must(t, err, "current run")
				if err := requireSettledReviews(t.Context(), f.store, task, run); !errors.Is(err, ErrWorkflowTurnActive) {
					t.Fatalf("active previous review: %v", err)
				}
			case "current_active":
				history, err := ownerReviewHistory(ctx, f.store, id, f.runID)
				must(t, err, "history")
				key := f.rootID + "\x00" + history[len(history)-1].ActionID
				runningProjectDeliveryReviews.Store(key, struct{}{})
				t.Cleanup(func() { runningProjectDeliveryReviews.Delete(key) })
			case "findings":
				_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET findings_json='["defect"]' WHERE action_id='review-a'`)
				must(t, err, "historical findings")
			case "running":
				_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET status='running' WHERE action_id='review-a'`)
				must(t, err, "historical running")
			case "current_unknown":
				_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET status='unknown' WHERE status='passed'`)
				must(t, err, "current unknown")
			case "scope":
				_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET baseline_json=json_set(baseline_json,'$.scope','["main.go"]') WHERE status='passed'`)
				must(t, err, "scope")
			case "reads":
				_, err := f.store.db.Exec(`UPDATE project_review_artifacts SET paths_json='["main.go","report.md"]'`)
				must(t, err, "read coverage")
			case "stale":
				tieredGitCommit(t, f.store.root.RootPath, "main.go", "package labels\n")
			}
			f.request(t, "record_acceptance", ownerFields(t, f, "complete"), false)
			prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
			if err != nil || prior.decision == nil || prior.decision.Outcome != "supplement" {
				t.Fatalf("hold displaced: %+v %v", prior, err)
			}
		})
	}
}

func TestAuditMergedToolFailureOwnerDecision(t *testing.T) {
	for _, mode := range []string{"timeout", "active_review", "active_workspace", "wrong_merge", "findings", "stale", "risk", "required_review", "missing_report"} {
		t.Run(mode, func(t *testing.T) {
			f := ownerMergedFixture(t, true)
			var err error
			if mode == "timeout" || mode == "findings" || mode == "risk" || mode == "required_review" {
				_, err = f.store.db.Exec(`UPDATE project_delivery_reviews SET baseline_json=(SELECT baseline_json FROM project_delivery_reviews WHERE status='passed'), status='failed', error='context deadline exceeded', findings_json='[]'`)
				must(t, err, "tool failures")
			}
			switch mode {
			case "active_review":
				key := f.rootID + "\x00review-a"
				runningProjectDeliveryReviews.Store(key, struct{}{})
				t.Cleanup(func() { runningProjectDeliveryReviews.Delete(key) })
			case "active_workspace":
				_, err = f.store.db.Exec(`UPDATE task_worktrees SET state='active'`)
			case "wrong_merge":
				_, err = f.store.db.Exec(`UPDATE task_worktrees SET merged_commit='bad'`)
			case "findings":
				_, err = f.store.db.Exec(`UPDATE project_delivery_reviews SET findings_json='["defect"]' WHERE action_id='review-a'`)
			case "stale":
				tieredGitCommit(t, f.store.root.RootPath, "main.go", "package labels\n")
			case "risk":
				tieredReviewDemand(t, f, "部署到生产环境")
			case "required_review":
				tieredReviewDemand(t, f, "本次交付必须经过独立复核")
			}
			must(t, err, "alter evidence")
			fields := ownerFields(t, f, "complete")
			if mode == "missing_report" {
				fields["owner_decision"].(*ownerDecision).Result = "invented result"
			}
			f.request(t, "record_acceptance", fields, false)
		})
	}
}
