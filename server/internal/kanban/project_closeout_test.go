package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type lcCloseoutFixture struct {
	*lcDialogActionFixture
	life  *PendingAskApprovalLifecycle
	next  func(context.Context, RouterAgentRequest) error
	seq   int
	runID string
}

func newLCCloseout(t *testing.T) *lcCloseoutFixture {
	t.Helper()
	f := &lcCloseoutFixture{runID: "run-closeout"}
	f.lcDialogActionFixture = newLCDialogActionFixture(t, "proj_closeout", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		err := f.next(ctx, req)
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, err
	})
	f.switchTaskToProject(t, "task-a")
	p := f.registerPilot(t, "task-a", 2)
	user := func() string { return p.ActorID }
	f.life = NewPendingAskApprovalLifecycle(f.svc, user)
	f.svc.SetApprovalCreator(f.life)
	f.svc.SetApprovalUserProvider(user)
	ctx := context.Background()
	graph := wfDef(wfNode("build", NodeKindAgent))
	graph.Completion = nodeDoneContract()
	run := &Runflow{ID: "run-closeout", TaskID: f.tasks["task-a"], Revision: 1, Graph: graph}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "create run")
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: "node-closeout", RunID: run.ID, NodeID: "build", Status: RunflowNodeSuccess, Output: map[string]any{"outcome": "done"}}), "node evidence")
	must(t, os.WriteFile(filepath.Join(f.store.root.RootPath, "result.txt"), []byte("result"), 0600), "artifact")
	return f
}

func (f *lcCloseoutFixture) request(t *testing.T, kind string, fields map[string]any, valid bool) PendingAsk {
	t.Helper()
	var out struct {
		State, Note string
		ApprovalID  string `json:"approval_id"`
		ActionID    string `json:"action_id"`
		Started     bool
	}
	var invoked bool
	var rejected error
	f.seq++
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		args := map[string]any{"task_id": f.tasks["task-a"], "action_seq": 0}
		if f.runID != "" {
			args["run_id"] = f.runID
		}
		for k, v := range fields {
			args[k] = v
		}
		raw, _ := json.Marshal(args)
		for _, tool := range req.Tools {
			if tool.Name != "project_"+kind {
				continue
			}
			invoked = true
			reply, err := tool.Handler(ctx, raw)
			if err != nil {
				rejected = err
				return nil
			}
			if err := json.Unmarshal([]byte(reply), &out); err != nil {
				return err
			}
			again, err := tool.Handler(ctx, raw)
			if err != nil || reply != again {
				return fmt.Errorf("proposal replay changed: %s / %s %v", reply, again, err)
			}
			return nil
		}
		return nil
	}
	f.postAndServe(t, fmt.Sprintf("closeout-%d", f.seq), "处理当前工作")
	if !invoked {
		t.Fatalf("missing tool %s", kind)
	}
	if !valid {
		if rejected == nil {
			t.Fatalf("%s should have rejected %v, got %+v", kind, fields, out)
		}
		return PendingAsk{}
	}
	if rejected != nil || out.State != "approval_requested" || out.ApprovalID == "" || out.Started {
		t.Fatalf("%s should only request approval: %+v %v", kind, out, rejected)
	}
	ask, err := NewPendingAskStore(f.store.db).GetPendingAsk(context.Background(), out.ApprovalID)
	if err != nil || ask.ActionKind != "project."+kind || ask.DecisionID != ProjectActionIntentRequestID(out.ActionID) {
		t.Fatalf("wrong approval %s: %v", ask.ActionKind, err)
	}
	if _, err = f.svc.ResumeApprovedProjectAction(context.Background(), ask); err == nil {
		t.Fatal("unapproved action executed")
	}
	return ask
}

func (f *lcCloseoutFixture) approve(t *testing.T, a PendingAsk) {
	t.Helper()
	ctx := context.Background()
	a = claimResume(t, f.life, a)
	for range 2 {
		result, err := f.svc.ResumeApprovedProjectAction(ctx, a)
		if err != nil || !result.Processed || result.Started || result.RunID != f.runID {
			t.Fatalf("%s: %+v %v", a.ActionKind, result, err)
		}
	}
	closed, err := f.life.CompleteTaskApprovalExecution(ctx, a.ID, PendingAskExecutionCompletion{ClaimToken: a.ExecutionClaimToken, Succeeded: true, Result: map[string]any{"processed": true, "run_id": f.runID}})
	if err != nil || closed.Status != PendingAskStatusExecuted {
		t.Fatalf("approval completion: %s %v", closed.Status, err)
	}
}
func lcEvidence(path string) map[string]any {
	return map[string]any{"items": []any{map[string]any{"text": "artifact", "evidence_class": "artifact", "evidence_ref": path}}}
}

func TestLCProjectCloseout(t *testing.T) {
	ctx := context.Background()
	f := newLCCloseout(t)
	f.request(t, "archive_task", map[string]any{"task_id": f.tasks["task-b"]}, false)
	f.request(t, "complete_task", map[string]any{"summary": "done", "run_id": "old"}, false)
	f.request(t, "complete_task", map[string]any{"summary": "done"}, false)
	f.request(t, "archive_task", nil, false)
	f.request(t, "record_acceptance", lcEvidence("missing.txt"), false)
	f.request(t, "record_acceptance", lcEvidence("."), false)
	f.request(t, "record_acceptance", map[string]any{"items": []any{map[string]any{"text": "claim", "evidence_class": "self_report"}}}, false)
	a := f.request(t, "record_acceptance", lcEvidence("result.txt"), true)
	if items, err := f.store.ListAcceptanceItems(ctx, a.TaskID, "run-closeout"); err != nil || len(items) != 0 {
		t.Fatalf("wrote before approval: %v %v", items, err)
	}
	f.approve(t, a)
	a = f.request(t, "complete_task", map[string]any{"summary": "verified result"}, true)
	task, err := f.store.GetTask(ctx, a.TaskID)
	if err != nil || isTerminalStatus(task.Status) {
		t.Fatal("completed before approval")
	}
	f.approve(t, a)
	a = f.request(t, "archive_task", nil, true)
	task, err = f.store.GetTask(ctx, a.TaskID)
	if err != nil || task.Status != StatusSuccess || task.ArchivedAt != "" {
		t.Fatalf("premature archive %+v %v", task, err)
	}
	f.approve(t, a)
	task, err = f.store.GetTask(ctx, a.TaskID)
	if err != nil || task.Status != StatusSuccess || task.ArchivedAt == "" {
		t.Fatalf("archive failed %+v %v", task, err)
	}
}
func TestLCProjectCloseoutRecheck(t *testing.T) {
	for _, mode := range []string{"artifact", "revoke", "generation", "run", "scope", "tamper"} {
		t.Run(mode, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := context.Background()
			a := claimResume(t, f.life, f.request(t, "record_acceptance", lcEvidence("result.txt"), true))
			switch mode {
			case "artifact":
				must(t, os.Rename(filepath.Join(f.store.root.RootPath, "result.txt"), filepath.Join(f.store.root.RootPath, "gone")), "move")
			case "revoke":
				must(t, f.svc.SetProjectDialogActionPilot(nil), "revoke")
			case "generation":
				f.svc.projectDialogActionPilot(f.rootID).CutoverGeneration++
			case "scope":
				a.ActionKind = "project.complete_task"
			case "tamper":
				a.ActionPrecondition["snapshot_hash"] = "invalid"
			case "run":
				must(t, f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "run-next", TaskID: a.TaskID, Revision: 1, Graph: wfDef(wfNode("other", NodeKindAgent))}), "new run")
			}
			if _, err := f.svc.ResumeApprovedProjectAction(ctx, a); err == nil {
				t.Fatal("stale approval applied")
			}
			if items, err := f.store.ListAcceptanceItems(ctx, a.TaskID, "run-closeout"); err != nil || len(items) > 0 {
				t.Fatal("unexpected write")
			}
		})
	}
}
func TestLCProjectCloseoutRepair(t *testing.T) {
	f := newLCCloseout(t)
	ctx := context.Background()
	fields := map[string]any{"node_run_id": "node-closeout", "instruction": "核对产物后修正"}
	f.request(t, "request_repair", map[string]any{"node_run_id": "wrong", "instruction": "修正"}, false)
	a := f.request(t, "request_repair", fields, true)
	before, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	if err != nil || before.Status != RunflowNodeSuccess {
		t.Fatal("premature requeue")
	}
	defer func() { f.svc.workflowDrives = nil }()
	f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(a.RootID, a.TaskID): {done: make(chan struct{})}}
	f.approve(t, a)
	after, err := f.store.RunflowNodeByID(ctx, before.ID)
	if err != nil || after.ExecutionGen != before.ExecutionGen+1 || after.RunID != before.RunID || after.Input["project_correction"] != fields["instruction"] {
		t.Fatalf("repair: %+v, %v", after, err)
	}
}

func TestLCProjectCloseoutReceipt(t *testing.T) {
	for _, state := range []string{"rejected", "processed"} {
		t.Run(state, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := context.Background()
			a := f.request(t, "record_acceptance", lcEvidence("result.txt"), true)
			if state == "rejected" {
				_, err := f.life.DecideTaskApproval(ctx, a.ID, PendingAskDecisionInput{Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser, ActorUserID: a.UserID})
				must(t, err, "reject")
			} else {
				f.approve(t, a)
			}
			snap, err := loadProjectActionSnapshot(ctx, f.store, a.DecisionID)
			must(t, err, "snapshot")
			var p projectCloseoutProposal
			must(t, json.Unmarshal([]byte(snap.Payload), &p), "decode")
			raw, found, err := priorCloseoutReceipt(ctx, f.store, p, a.UserID)
			var result struct {
				State     string
				Processed bool
			}
			if err != nil || !found || json.Unmarshal([]byte(raw), &result) != nil || result.State != state || result.Processed != (state == "processed") {
				t.Fatalf("receipt: %v %v %s", found, err, raw)
			}
			p.Args.Items[0].EvidenceRef = "other.txt"
			if _, _, err = priorCloseoutReceipt(ctx, f.store, p, a.UserID); err == nil {
				t.Fatal("accepted replacement evidence on replay")
			}
		})
	}
}

func TestLCProjectCloseoutOtherCardBlocksCompletion(t *testing.T) {
	f := newLCCloseout(t)
	ctx := context.Background()
	f.approve(t, f.request(t, "record_acceptance", lcEvidence("result.txt"), true))
	req := f.request(t, "complete_task", map[string]any{"summary": "reviewed"}, true)
	other := f.request(t, "record_acceptance", lcEvidence("result.txt"), true)
	_, err := f.svc.ResumeApprovedProjectAction(ctx, claimResume(t, f.life, req))
	if err == nil {
		t.Fatal("ignored a second open approval")
	}
	task, err := f.store.GetTask(ctx, other.TaskID)
	if err != nil || isTerminalStatus(task.Status) {
		t.Fatalf("unexpected completion: %s %v", task.Status, err)
	}
}

// Use an actual two-parent merge and the same short SHA + subject as gitview.MergeBranch.
// The historical directory is absent, as it is after successful teardown.
func ownerMergedFixture(t *testing.T, priorStatus string, supplement bool) *lcCloseoutFixture {
	t.Helper()
	f := ownerFixture(t, "context deadline exceeded")
	ctx, id, dir := t.Context(), f.tasks["task-a"], f.store.root.RootPath
	gitForTest(t, dir, "checkout", "-b", "node-label")
	tieredGitCommit(t, dir, "main.go", "package labels\n\nfunc Label() string { return \"blue\" }\n")
	gitForTest(t, dir, "checkout", "task-delivery")
	gitForTest(t, dir, "merge", "--no-ff", "node-label", "-m", "Merge branch 'node-label'")
	merge := strings.TrimSpace(gitForTest(t, dir, "log", "--oneline", "-1"))
	e, err := f.store.UpsertWorktreeEntry(ctx, WorktreeEntry{TaskID: id, WorktreeID: "node-label", Branch: "node-label", Path: filepath.Join(dir, ".worktree", "node-label"), RunflowNodeID: "node-closeout", State: WorktreeStateClosed, MergedCommit: merge})
	must(t, err, "closed registry")
	_, err = f.store.db.Exec("UPDATE runflows SET integration_branch='task-delivery' WHERE id=?", f.runID)
	must(t, err, "integration target")
	output := map[string]any{"outcome": "done", "worktree": workflowWorktreeOutput(WorkflowNodeWorktreeResult{Merged: true, Commit: merge})}
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: e.RunflowNodeID, RunID: f.runID, NodeID: "build", Status: RunflowNodeSuccess, WorktreePath: e.Path, WorktreeID: e.WorktreeID, WorktreeBranch: e.Branch, Output: output}), "node receipt")
	switch priorStatus {
	case "failed": // ownerFixture 已写入超时记录。
	case "unknown":
		_, err = f.store.db.Exec("UPDATE project_delivery_reviews SET status='unknown',error=? WHERE action_id='review-a'", lostReviewReason)
		must(t, err, "historical unknown")
	default:
		t.Fatalf("unexpected prior review status %q", priorStatus)
	}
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
