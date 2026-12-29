package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectOwnerDispositionLifecycle(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	id := f.tasks["task-a"]
	must(t, f.svc.SetProjectDialogActionPilot(nil), "owner")
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
	must(t, err, "route")
	_, err = f.svc.BindProjectTask(ctx, f.rootID, id, state.Generation, f.svc.ApprovalUser())
	must(t, err, "owner binding")

	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		tool := tools["project_disposition"]
		if tool.Handler == nil {
			return fmt.Errorf("missing project_disposition")
		}
		task, err := f.store.GetTask(ctx, id)
		if err != nil {
			return err
		}
		run, _, err := f.svc.runflowForTask(ctx, f.store, id)
		if err != nil {
			return err
		}
		stamp, err := projectDispositionVersion(ctx, f.store, task, run)
		if err != nil {
			return err
		}
		args := map[string]any{"task_id": id, "run_id": f.runID, "action_seq": 0, "disposition": map[string]any{"kind": "risk", "version": stamp, "basis": "任务范围已变化", "risk": "未执行上线验证", "evidence": "原始交付与节点记录"}}
		got, err := lcInvokeActionTool(ctx, tool, args)
		if err != nil || !got.Processed {
			return fmt.Errorf("risk: %+v %v", got, err)
		}
		replay, err := lcInvokeActionTool(ctx, tool, args)
		if err != nil || replay.ActionID != got.ActionID {
			return fmt.Errorf("replay: %v", err)
		}
		latest, err := f.store.GetTask(ctx, id)
		if err != nil {
			return err
		}
		if isTerminalStatus(latest.Status) {
			return fmt.Errorf("risk changed status to %q", latest.Status)
		}
		return nil
	}
	f.postAndServe(t, "disposition", "记录风险")
	card, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "run")
	stamp, err := projectDispositionVersion(ctx, f.store, card, run)
	must(t, err, "stamp")
	a := f.request(t, "disposition", map[string]any{"disposition": map[string]any{"kind": "terminated", "basis": "需求已撤销", "risk": "仍未上线", "evidence": "现有交付保持原样", "version": stamp}}, true)
	f.approve(t, a)
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_archive_task" {
				continue
			}
			got, err := lcInvokeActionTool(ctx, tool, map[string]any{"task_id": id, "run_id": f.runID, "action_seq": 0})
			if err != nil || !got.Processed {
				return fmt.Errorf("archive: %v", err)
			}
			return nil
		}
		return fmt.Errorf("archive tool missing")
	}
	f.postAndServe(t, "archive", "归档已被取消的卡片")
	task, err := f.store.GetTask(ctx, id)
	if err != nil || task.Status != StatusCancelled || task.ArchivedAt == "" {
		t.Fatalf("status=%s archive=%s err=%v", task.Status, task.ArchivedAt, err)
	}
	events, err := f.store.ListEvents(ctx, id)
	must(t, err, "events")
	var count int
	for _, e := range events {
		if e.Type == "project_disposition" {
			b, _ := json.Marshal(e.Payload)
			if !strings.Contains(string(b), "risk") {
				t.Fatal("missing risk")
			}
			count++
		}
	}
	if count != 2 {
		t.Fatalf("expected exactly two audit records, got %d", count)
	}
}

func TestProjectDispositionGuards(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, task.ID)
	must(t, err, "run")
	version, err := projectDispositionVersion(ctx, f.store, task, run)
	must(t, err, "version")
	for _, kind := range []string{"superseded", "external_verified", "complete", "unknown"} {
		d := &projectDisposition{Kind: kind, Version: version, Basis: "x", Evidence: "y", Risk: "z", RelatedTaskID: task.ID}
		if _, err := checkProjectDisposition(ctx, f.svc, f.store, task, run, d); err == nil {
			t.Errorf("accepted unsupported or self-referencing %q", kind)
		}
	}
	d := &projectDisposition{Kind: "terminated", Version: version, Basis: "x", Evidence: "y", Risk: "z"}
	task.Status = StatusRunning
	if _, err := checkProjectDisposition(ctx, f.svc, f.store, task, run, d); err == nil {
		t.Fatal("accepted running")
	}
	task.Status = StatusPending
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: "node-closeout", RunID: run.ID, NodeID: "build", Status: RunflowNodeRunning}), "worker active")
	if _, err := checkProjectDisposition(ctx, f.svc, f.store, task, run, d); err == nil {
		t.Fatal("accepted changed node")
	}
}

func TestProjectDispositionOtherTask(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	f.switchTaskToProject(t, "task-b")
	card, err := f.store.GetTask(ctx, f.tasks["task-a"])
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, card.ID)
	must(t, err, "run")
	version, err := projectDispositionVersion(ctx, f.store, card, run)
	must(t, err, "version")
	d := &projectDisposition{Kind: "superseded", Version: version, Basis: "replacement", Evidence: "other card", Risk: "open", RelatedTaskID: f.tasks["task-b"]}
	_, err = checkProjectDisposition(ctx, f.svc, f.store, card, run, d)
	must(t, err, "same project")
	d.RelatedTaskID = "not-in-project"
	if _, err = checkProjectDisposition(ctx, f.svc, f.store, card, run, d); err == nil {
		t.Fatal("unknown replacement")
	}
	other, err := f.store.GetTask(ctx, f.tasks["task-b"])
	must(t, err, "other")
	dir := f.store.root.RootPath
	tieredGitDocs(t, dir)
	tree := filepath.Join(dir, ".worktree", "task-evidence")
	cmd := exec.Command("git", "-C", dir, "worktree", "add", "-b", "task-evidence", tree)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worktree: %s %v", data, err)
	}
	other.WorktreePath, other.WorktreeRootID, other.WorktreeBuilt, other.CreateWorktree, other.WorktreeBranchMode = tree, other.RootID, true, true, "new"
	must(t, f.store.SetWorktreeRefsAndTask(ctx, other), "refs")
	f.svc.registerPrimaryWorktree(ctx, f.store, other)
	line := card.ID + " evidence checked"
	tieredGitCommit(t, tree, "report.md", line+"\n#318 other evidence\n")
	base, err := CaptureProjectDeliveryBaseline(ctx, tree)
	must(t, err, "baseline")
	d.Kind, d.RelatedTaskID, d.Evidence, d.Report, d.Commit = "external_verified", other.ID, line, "report.md", base.Commit
	_, err = checkProjectDisposition(ctx, f.svc, f.store, card, run, d)
	must(t, err, "external evidence")
	d.Evidence = "#318 other evidence"
	if _, err = checkProjectDisposition(ctx, f.svc, f.store, card, run, d); err == nil {
		t.Fatal("unrelated citation")
	}
	d.Evidence = line
	tieredGitCommit(t, tree, "report.md", "changed")
	if _, err = checkProjectDisposition(ctx, f.svc, f.store, card, run, d); err == nil {
		t.Fatal("stale report")
	}
}

func TestProjectDispositionMixedTargets(t *testing.T) {
	p := &ProjectDialogActionPilot{injected: true}
	owner := &ProjectDialogActionPilot{ownerRevision: 1}
	turn := &ProjectContextTurn{dialogTargets: map[string]*ProjectDialogActionPilot{"a": p, "b": owner}}
	if !hasDispositionTarget(turn, p) || durableDispositionTarget(p) {
		t.Fatal("authority depends on first task")
	}
	delete(turn.dialogTargets, "b")
	if hasDispositionTarget(turn, p) {
		t.Fatal("delegated only")
	}
}
