package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// savedWorkflowFixture 发布两张不同的 Workflow，并把工作流执行器换成测试替身：
// 调度适配器只能从已发布版本取图，不能自己造图，也不该启动真实 Agent。
func savedWorkflowFixture(t *testing.T) (*AppContext, *kanban.Service, string) {
	t.Helper()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(kanban.NewWriterGate())
	svc.Workflows = kanban.NewWorkflowStoreAt(t.TempDir())
	svc.SetWorkflowNodeRunner(&fakeWorkflowRunner{sessionKey: "session-scheduled"})

	var graph kanban.WorkflowDefinition
	if err := json.Unmarshal([]byte(wfGraphJSON), &graph); err != nil {
		t.Fatalf("decode workflow graph: %v", err)
	}
	for _, id := range []string{"wf-a", "wf-b"} {
		if _, err := svc.Workflows.CreateDraft(context.Background(), id, "", "tester", graph); err != nil {
			t.Fatalf("CreateDraft(%s): %v", id, err)
		}
		if _, err := svc.Workflows.PublishDraft(context.Background(), id, "r1", "tester"); err != nil {
			t.Fatalf("PublishDraft(%s): %v", id, err)
		}
	}
	return &AppContext{Kanban: svc}, svc, root.ID
}

func TestValidateSavedWorkflowRejectsUnknownAndForeignPublishedVersions(t *testing.T) {
	app, _, _ := savedWorkflowFixture(t)
	ctx := context.Background()
	if err := app.ValidateSavedWorkflow(ctx, "wf-a", "wf-a:v1"); err != nil {
		t.Fatalf("published version rejected: %v", err)
	}
	if err := app.ValidateSavedWorkflow(ctx, "wf-a", "wf-a:v9"); err == nil {
		t.Fatal("unknown version accepted")
	}
	if err := app.ValidateSavedWorkflow(ctx, "wf-b", "wf-a:v1"); err == nil {
		t.Fatal("version owned by another workflow accepted")
	}
	if err := app.ValidateSavedWorkflow(ctx, "wf-a", ""); err == nil ||
		!strings.Contains(err.Error(), "workflow_version_id required") {
		t.Fatalf("unpinned version error = %v, want explicit version rejection", err)
	}
}

func TestRunSavedWorkflowRejectsVersionFromOtherWorkflow(t *testing.T) {
	app, svc, rootID := savedWorkflowFixture(t)
	err := app.RunSavedWorkflow(context.Background(), rootID, "wf-a", "wf-b:v1")
	if err == nil || !strings.Contains(err.Error(), "belongs to workflow") {
		t.Fatalf("foreign version error = %v, want ownership rejection", err)
	}
	tasks, err := svc.ListTasks(context.Background(), rootID, kanban.ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("rejected run created %d tasks, want none", len(tasks))
	}
}

func TestRunSavedWorkflowRequiresExplicitVersion(t *testing.T) {
	app, svc, rootID := savedWorkflowFixture(t)
	err := app.RunSavedWorkflow(context.Background(), rootID, "wf-a", "")
	if err == nil || !strings.Contains(err.Error(), "workflow_version_id required") {
		t.Fatalf("unpinned run error = %v, want explicit version rejection", err)
	}
	tasks, err := svc.ListTasks(context.Background(), rootID, kanban.ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("unpinned run created %d tasks, want none", len(tasks))
	}
}

func TestRunSavedWorkflowRunsPublishedVersion(t *testing.T) {
	ctx := context.Background()
	app, svc, rootID := savedWorkflowFixture(t)
	if err := app.RunSavedWorkflow(ctx, rootID, "wf-a", "wf-a:v1"); err != nil {
		t.Fatalf("RunSavedWorkflow: %v", err)
	}
	tasks, err := svc.ListTasks(ctx, rootID, kanban.ListTasksOptions{})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, err = %v, want one scheduled task", tasks, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := svc.WaitWorkflowRunIdle(waitCtx, rootID, tasks[0].ID); err != nil {
		t.Fatalf("WaitWorkflowRunIdle: %v", err)
	}
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	engine, err := store.TaskEngine(ctx, tasks[0].ID)
	if err != nil || engine.WorkflowRunID == "" {
		t.Fatalf("engine = %+v, err = %v, want workflow engine", engine, err)
	}
	run, err := store.WorkflowRunByID(ctx, engine.WorkflowRunID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if run.Version != "wf-a:v1" {
		t.Fatalf("run version = %q, want pinned published version", run.Version)
	}
	if len(run.Graph.Nodes) != 1 || run.Graph.Nodes[0].ID != "a" {
		t.Fatalf("run graph = %+v, want the saved workflow graph", run.Graph)
	}
}
