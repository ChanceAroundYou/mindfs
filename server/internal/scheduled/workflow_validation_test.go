package scheduled

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

type workflowValidatorSpy struct {
	err        error
	calls      int
	workflowID string
	versionID  string
}

func (v *workflowValidatorSpy) ValidateSavedWorkflow(_ context.Context, workflowID, versionID string) error {
	v.calls++
	v.workflowID, v.versionID = workflowID, versionID
	return v.err
}

func TestScheduledCreateRejectsUnknownWorkflowVersionBeforePersisting(t *testing.T) {
	root := fs.NewRootInfo("scheduled-root", "scheduled-root", t.TempDir())
	svc := NewService(schedulerTestRegistry{root: root})
	validator := &workflowValidatorSpy{err: errors.New("version not found")}
	svc.SetWorkflowValidator(validator)

	_, err := svc.Create(context.Background(), SaveInput{
		RootID: root.ID, Name: "nightly", Enabled: true, TaskCron: "0 1 * * *",
		WorkflowID: "wf-saved", WorkflowVersionID: "wf-saved:v9",
	})
	if err == nil || !strings.Contains(err.Error(), "version not found") {
		t.Fatalf("Create error = %v, want workflow version rejection", err)
	}
	tasks, err := NewStore(root).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("stored tasks = %+v, want no persisted task", tasks)
	}
	if validator.calls != 1 || validator.workflowID != "wf-saved" || validator.versionID != "wf-saved:v9" {
		t.Fatalf("validator calls = %+v, want one check of the pinned workflow version", validator)
	}
}

func TestScheduledUpdateRejectsForeignVersionAndPreservesStoredTask(t *testing.T) {
	root := fs.NewRootInfo("scheduled-root", "scheduled-root", t.TempDir())
	store := NewStore(root)
	original := Task{
		ID: "task-1", RootID: root.ID, Name: "old", Enabled: true, TaskCron: "0 1 * * *",
		Prompt: "old prompt", WorkflowID: "wf-saved", WorkflowVersionID: "wf-saved:v1",
	}
	if err := store.Save([]Task{original}); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	svc := NewService(schedulerTestRegistry{root: root})
	validator := &workflowValidatorSpy{err: errors.New("version belongs to another workflow")}
	svc.SetWorkflowValidator(validator)

	_, err := svc.Update(context.Background(), SaveInput{
		ID: "task-1", RootID: root.ID, Name: "changed", Enabled: true, TaskCron: "0 2 * * *",
		Prompt: "changed prompt", WorkflowID: "wf-saved", WorkflowVersionID: "wf-other:v1",
	})
	if err == nil || !strings.Contains(err.Error(), "another workflow") {
		t.Fatalf("Update error = %v, want workflow ownership rejection", err)
	}
	tasks, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Name != original.Name || tasks[0].Prompt != original.Prompt ||
		tasks[0].WorkflowVersionID != original.WorkflowVersionID || tasks[0].TaskCron != original.TaskCron {
		t.Fatalf("stored tasks = %+v, want the unchanged original record", tasks)
	}
	if validator.calls != 1 || validator.workflowID != "wf-saved" || validator.versionID != "wf-other:v1" {
		t.Fatalf("validator calls = %+v, want one check of the updated workflow version", validator)
	}
}

func TestReloadRootRegistersOnlyTasksWithPinnedSavedWorkflow(t *testing.T) {
	root := fs.NewRootInfo("scheduled-root", "scheduled-root", t.TempDir())
	store := NewStore(root)
	if err := store.Save([]Task{
		{ID: "legacy", RootID: root.ID, Name: "legacy", Enabled: true, TaskCron: "0 1 * * *"},
		{ID: "unpinned", RootID: root.ID, Name: "unpinned", Enabled: true, TaskCron: "0 2 * * *", WorkflowID: "wf-saved"},
		{ID: "pinned", RootID: root.ID, Name: "pinned", Enabled: true, TaskCron: "0 3 * * *", WorkflowID: "wf-saved", WorkflowVersionID: "wf-saved:v1"},
	}); err != nil {
		t.Fatalf("seed tasks: %v", err)
	}
	svc := NewService(schedulerTestRegistry{root: root})
	if err := svc.ReloadRoot(root.ID); err != nil {
		t.Fatalf("ReloadRoot: %v", err)
	}
	svc.mu.Lock()
	entries := len(svc.entries[root.ID])
	svc.mu.Unlock()
	if entries != 1 {
		t.Fatalf("cron entries = %d, want only the fully pinned task", entries)
	}
	tasks, err := svc.List(context.Background(), root.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 3 {
		t.Fatalf("listed tasks = %d, want all three including legacy tasks", len(tasks))
	}
}

func TestScheduledUpdateAllowsLegacyDisableWithoutWorkflow(t *testing.T) {
	root := fs.NewRootInfo("scheduled-root", "scheduled-root", t.TempDir())
	store := NewStore(root)
	original := Task{
		ID: "legacy", RootID: root.ID, Name: "legacy", Enabled: true,
		TaskCron: "0 1 * * *", Prompt: "old prompt",
	}
	if err := store.Save([]Task{original}); err != nil {
		t.Fatalf("seed legacy task: %v", err)
	}
	svc := NewService(schedulerTestRegistry{root: root})
	validator := &workflowValidatorSpy{}
	svc.SetWorkflowValidator(validator)

	updated, err := svc.Update(context.Background(), SaveInput{
		ID: original.ID, RootID: root.ID, Name: "renamed", Enabled: false,
		TaskCron: "0 2 * * *", Prompt: "new prompt",
	})
	if err != nil {
		t.Fatalf("legacy Update = %v, want edit and disable without workflow fields", err)
	}
	if updated.Name != "renamed" || updated.Enabled || updated.TaskCron != "0 2 * * *" ||
		updated.Prompt != "new prompt" || updated.WorkflowID != "" || updated.WorkflowVersionID != "" {
		t.Fatalf("updated task = %+v, want edited and disabled legacy task", updated)
	}
	stored, err := svc.findTask(root.ID, original.ID)
	if err != nil {
		t.Fatalf("reload legacy task: %v", err)
	}
	if stored.Name != updated.Name || stored.Enabled || stored.TaskCron != updated.TaskCron ||
		stored.Prompt != updated.Prompt {
		t.Fatalf("stored task = %+v, want persisted legacy edit without workflow fields", stored)
	}
	svc.mu.Lock()
	entries := len(svc.entries[root.ID])
	svc.mu.Unlock()
	if entries != 0 {
		t.Fatalf("cron entries = %d, want legacy task excluded after Update", entries)
	}
	if validator.calls != 0 {
		t.Fatalf("validator calls = %d, want no validation without workflow fields", validator.calls)
	}
}

func TestScheduledUpdateAllowsEditingEnabledLegacyWithoutWorkflow(t *testing.T) {
	root := fs.NewRootInfo("scheduled-root", "scheduled-root", t.TempDir())
	if err := NewStore(root).Save([]Task{{
		ID: "legacy", RootID: root.ID, Name: "legacy", Enabled: true, TaskCron: "0 1 * * *",
	}}); err != nil {
		t.Fatalf("seed legacy task: %v", err)
	}
	svc := NewService(schedulerTestRegistry{root: root})

	updated, err := svc.Update(context.Background(), SaveInput{
		ID: "legacy", RootID: root.ID, Name: "renamed", Enabled: true, TaskCron: "0 2 * * *",
	})
	if err != nil {
		t.Fatalf("enabled legacy Update = %v, want edit without workflow fields", err)
	}
	if updated.Name != "renamed" || updated.TaskCron != "0 2 * * *" {
		t.Fatalf("updated task = %+v, want edited legacy task", updated)
	}
	svc.mu.Lock()
	entries := len(svc.entries[root.ID])
	svc.mu.Unlock()
	if entries != 0 {
		t.Fatalf("cron entries = %d, want enabled legacy task excluded from cron", entries)
	}
}

func TestScheduledUpdateRejectsLegacyReEnableWithoutWorkflow(t *testing.T) {
	svc, root, runner := scheduledFixture(t, Task{
		ID: "legacy", RootID: "scheduled-root", Name: "legacy", Enabled: false, TaskCron: "0 1 * * *",
	})
	validator := &workflowValidatorSpy{}
	svc.SetWorkflowValidator(validator)

	_, err := svc.Update(context.Background(), SaveInput{
		ID: "legacy", RootID: root.ID, Name: "changed", Enabled: true, TaskCron: "0 2 * * *",
	})
	if err == nil || !strings.Contains(err.Error(), "workflow_id") {
		t.Fatalf("legacy re-enable error = %v, want saved workflow requirement", err)
	}
	stored, err := svc.findTask(root.ID, "legacy")
	if err != nil {
		t.Fatalf("reload legacy task: %v", err)
	}
	if stored.Enabled || stored.Name != "legacy" || stored.TaskCron != "0 1 * * *" {
		t.Fatalf("stored task = %+v, want unchanged disabled legacy task", stored)
	}
	if validator.calls != 0 {
		t.Fatalf("validator calls = %d, want no validation without workflow fields", validator.calls)
	}
	if _, err := svc.RunNow(context.Background(), root.ID, "legacy"); err == nil {
		t.Fatal("legacy RunNow unexpectedly succeeded")
	}
	if runner.called {
		t.Fatal("legacy update/run called saved workflow runner")
	}
}
