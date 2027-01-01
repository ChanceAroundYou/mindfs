package mindfs

import (
	"context"
	"testing"
	"time"
)

type projectResourceFoldReader map[string][]FoldUsageSample

func (r projectResourceFoldReader) SessionFoldUsage(_ context.Context, _, key string) ([]FoldUsageSample, error) {
	return r[key], nil
}

func TestProjectResourceSummaryUsesAuthorizedTasksAndReportsCoverage(t *testing.T) {
	f := nativeDialogFixture(t, "resource-summary", nil)
	ctx := context.Background()
	turn := &ProjectContextTurn{
		RootID: f.rootID, ProjectID: f.ref.ProjectID, ContextKey: ProjectMainContextKey,
		OwnerID: f.binds["main"].OwnerID, Ref: f.ref, holder: f.rs,
	}
	taskID := f.tasks["task-a"]
	depID := f.tasks["task-b"]
	if _, err := f.store.UpsertWorktreeEntry(ctx, WorktreeEntry{TaskID: taskID, WorktreeID: "wt-active", RootID: f.rootID, State: WorktreeStateActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpsertWorktreeEntry(ctx, WorktreeEntry{TaskID: depID, WorktreeID: "wt-conflict", RootID: f.rootID, State: WorktreeStateNeedsUser, ConflictFiles: []string{"a.go"}}); err != nil {
		t.Fatal(err)
	}
	run := &Runflow{ID: "run-resource", TaskID: taskID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "worker", Name: "Worker", Kind: NodeKindAgent}}}}
	if err := f.store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	unknownRun := &Runflow{ID: "run-resource-unmeasured", TaskID: depID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "worker", Name: "Worker", Kind: NodeKindAgent}}}}
	if err := f.store.CreateRunflowAndSetEngine(ctx, unknownRun); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertRunflowNode(ctx, RunflowNode{ID: "nr-resource", RunID: run.ID, NodeID: "worker", SessionKey: "worker-session", Status: RunflowNodeRunning}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, StatusRunning, taskID); err != nil {
		t.Fatal(err)
	}
	measuredAt := time.Now().UTC()
	f.svc.SetFoldUsageReader(projectResourceFoldReader{"worker-session": {{At: measuredAt, Input: 120, Output: 44, Cached: 30}}})
	out, err := projectResourceSummary(ctx, f.svc, f.store, turn, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	summary := out["summary"].(map[string]any)
	usage := summary["worker_usage"].(map[string]any)
	concurrency := summary["concurrency"].(map[string]any)
	worktrees := summary["worktrees"].(map[string]any)
	if summary["task_count"] != 2 || usage["input_tokens"] != 120 || usage["output_tokens"] != 44 || usage["cached_tokens"] != 30 || usage["measured_runs"] != 1 {
		t.Fatalf("summary usage = %#v", usage)
	}
	if concurrency["running_tasks"] != 1 || concurrency["running_workers"] != 1 || worktrees["active"] != 1 || worktrees["needs_user"] != 1 {
		t.Fatalf("resources concurrency=%#v worktrees=%#v", concurrency, worktrees)
	}
	if usage["cost"] != nil || usage["cost_state"] != "not_reported" || usage["unmeasured_runs"] != 1 {
		t.Fatalf("cost or missing usage was presented as measured: %#v", usage)
	}
	if out["next_offset"] != nil {
		t.Fatalf("unexpected next offset: %#v", out["next_offset"])
	}
	page, err := projectResourceSummary(ctx, f.svc, f.store, turn, "", 1)
	if err != nil || len(page["items"].([]projectResourceTask)) != 1 {
		t.Fatalf("page = %#v err=%v", page, err)
	}
	if missing, err := projectResourceSummary(ctx, f.svc, f.store, turn, "not-in-project", 0); err != nil || missing["state"] != "not_found" {
		t.Fatalf("out-of-scope task = %#v err=%v", missing, err)
	}
	scope := projectDialogMainBinding(turn)
	compact, err := projectResourceOverview(ctx, f.store, scope)
	if err != nil {
		t.Fatal(err)
	}
	compactSummary := compact["summary"].(map[string]any)
	compactConcurrency := compactSummary["concurrency"].(map[string]int)
	compactConflicts := compactSummary["conflicts"].(map[string]int)
	if compactConcurrency["running_tasks"] != 1 || compactConcurrency["running_workers"] != 1 || compactConcurrency["unknown_tasks"] != 0 || compactConflicts["worktrees_needing_user"] != 1 {
		t.Fatalf("compact overview lost current worker/worktree state: %#v", compactSummary)
	}
	if compact["project_capacity"] == nil || compactSummary["worker_usage"] != nil || compact["items"] != nil {
		t.Fatalf("overview returned full resource details or omitted capacity: %#v", compact)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, StatusRunning, depID); err != nil {
		t.Fatal(err)
	}
	if err := setTaskEngine(ctx, f.store.db, depID, EngineWorkflow, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpsertWorktreeEntry(ctx, WorktreeEntry{TaskID: depID, WorktreeID: "wt-conflict-other-root", RootID: "remote-root", State: WorktreeStateNeedsUser, ConflictOutput: "CONFLICT"}); err != nil {
		t.Fatal(err)
	}
	compact, err = projectResourceOverview(ctx, f.store, scope)
	if err != nil {
		t.Fatal(err)
	}
	compactSummary = compact["summary"].(map[string]any)
	compactConcurrency = compactSummary["concurrency"].(map[string]int)
	compactConflicts = compactSummary["conflicts"].(map[string]int)
	if compactConcurrency["running_tasks"] != 2 || compactConcurrency["running_workers"] != 1 || compactConcurrency["unknown_tasks"] != 1 || compactConflicts["worktrees_needing_user"] != 2 {
		t.Fatalf("dangling/cross-task run or alternate worktree root was misreported: %#v", compactSummary)
	}
	boundTasks, err := projectResourceTasks(ctx, f.store, scope, depID)
	if err != nil || len(boundTasks) != 1 {
		t.Fatalf("bound task read: tasks=%v err=%v", boundTasks, err)
	}
	detailed, err := projectResourceTaskSummary(ctx, f.svc, f.store, boundTasks[0])
	if err != nil || detailed.RunningWorkers != 0 || detailed.ConcurrencyState != "unknown" {
		t.Fatalf("detailed resources trusted a cross-task run: detail=%+v err=%v", detailed, err)
	}
}
