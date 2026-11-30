package scheduled

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
)

type schedulerTestRegistry struct {
	usecase.Registry
	root fs.RootInfo
}

func (r schedulerTestRegistry) GetRoot(id string) (fs.RootInfo, error) {
	if id != r.root.ID {
		return fs.RootInfo{}, context.Canceled
	}
	return r.root, nil
}

type workflowRunnerSpy struct {
	called                        bool
	rootID, workflowID, versionID string
	err                           error
}

func (s *workflowRunnerSpy) RunSavedWorkflow(_ context.Context, rootID, workflowID, versionID string) error {
	s.called = true
	s.rootID, s.workflowID, s.versionID = rootID, workflowID, versionID
	return s.err
}

func scheduledFixture(t *testing.T, task Task) (*Service, fs.RootInfo, *workflowRunnerSpy) {
	t.Helper()
	root := fs.NewRootInfo("scheduled-root", "scheduled-root", t.TempDir())
	if err := NewStore(root).Save([]Task{task}); err != nil {
		t.Fatalf("save task: %v", err)
	}
	spy := &workflowRunnerSpy{}
	svc := NewService(schedulerTestRegistry{root: root})
	svc.SetWorkflowRunner(spy)
	return svc, root, spy
}

func TestScheduledWorkflowRunUsesSavedWorkflowRunner(t *testing.T) {
	svc, root, spy := scheduledFixture(t, Task{
		ID: "task-1", RootID: "scheduled-root", Name: "nightly", Enabled: true,
		WorkflowID: "wf-saved", WorkflowVersionID: "wf-saved:v2",
	})
	if _, err := svc.RunNow(context.Background(), root.ID, "task-1"); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if !spy.called || spy.workflowID != "wf-saved" || spy.versionID != "wf-saved:v2" {
		t.Fatalf("runner call = %+v, want saved workflow identity", spy)
	}
}

func TestScheduledAcceptedLaunchDoesNotMarkWorkflowCompleted(t *testing.T) {
	previousRun := time.Date(2026, time.November, 1, 2, 3, 4, 0, time.UTC)
	previousSuccess := time.Date(2026, time.November, 2, 3, 4, 5, 0, time.UTC)
	svc, root, spy := scheduledFixture(t, Task{
		ID: "task-1", RootID: "scheduled-root", Name: "nightly", Enabled: true,
		WorkflowID: "wf-saved", WorkflowVersionID: "wf-saved:v2",
		LastRunAt: &previousRun, LastSuccessAt: &previousSuccess, LastError: "stale dispatch error",
	})
	// RunSavedWorkflow 只唤醒异步 Workflow driver；返回 nil 代表派发被接受，
	// 不代表节点已经跑完，更不代表整条 Workflow 成功。
	if _, err := svc.RunNow(context.Background(), root.ID, "task-1"); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if !spy.called {
		t.Fatal("accepted launch did not call saved workflow runner")
	}
	stored, err := svc.findTask(root.ID, "task-1")
	if err != nil {
		t.Fatalf("reload accepted task: %v", err)
	}
	if stored.LastRunAt == nil || !stored.LastRunAt.After(previousRun) {
		t.Fatalf("accepted launch must record dispatch time: last_run=%v, previous=%v", stored.LastRunAt, previousRun)
	}
	if stored.LastSuccessAt == nil || !stored.LastSuccessAt.Equal(previousSuccess) {
		t.Fatalf("dispatch acceptance must not mark workflow completion: last_success=%v, want previous %v", stored.LastSuccessAt, previousSuccess)
	}
	if stored.LastError != "" {
		t.Fatalf("accepted launch must clear immediate dispatch error: last_error=%q", stored.LastError)
	}
}

func TestScheduledLegacyTaskIsRejected(t *testing.T) {
	svc, root, spy := scheduledFixture(t, Task{ID: "legacy", RootID: "scheduled-root", Name: "legacy", Enabled: true})
	tasks, err := svc.List(context.Background(), root.ID)
	if err != nil || len(tasks) != 1 || tasks[0].ID != "legacy" {
		t.Fatalf("legacy task must remain readable: tasks=%+v err=%v", tasks, err)
	}
	if _, err := svc.RunNow(context.Background(), root.ID, "legacy"); err == nil {
		t.Fatal("legacy scheduled task unexpectedly ran")
	}
	if spy.called {
		t.Fatal("legacy task called workflow runner")
	}
	stored, err := svc.findTask(root.ID, "legacy")
	if err != nil {
		t.Fatalf("reload legacy task: %v", err)
	}
	if !strings.Contains(stored.LastError, "saved workflow") {
		t.Fatalf("legacy rejection not recorded: last_error=%q", stored.LastError)
	}
}

func TestScheduledRunRequiresPinnedWorkflowVersion(t *testing.T) {
	svc, root, spy := scheduledFixture(t, Task{
		ID: "unpinned", RootID: "scheduled-root", Name: "nightly", Enabled: true,
		WorkflowID: "wf-saved",
	})
	if _, err := svc.RunNow(context.Background(), root.ID, "unpinned"); err == nil ||
		!strings.Contains(err.Error(), "workflow_version_id") {
		t.Fatalf("unpinned run error = %v, want explicit workflow_version_id rejection", err)
	}
	if spy.called {
		t.Fatal("unpinned task called workflow runner")
	}
	stored, err := svc.findTask(root.ID, "unpinned")
	if err != nil {
		t.Fatalf("reload unpinned task: %v", err)
	}
	if !strings.Contains(stored.LastError, "workflow_version_id") {
		t.Fatalf("unpinned rejection not recorded: last_error=%q", stored.LastError)
	}
}

func TestScheduledInputRequiresSavedWorkflow(t *testing.T) {
	svc := NewService(nil)
	in := SaveInput{RootID: "root", Name: "nightly", TaskCron: "0 1 * * *", Prompt: "ignored"}
	if err := svc.validateInput(in); err == nil || !strings.Contains(err.Error(), "workflow_id") {
		t.Fatalf("missing workflow_id error = %v", err)
	}
	in.WorkflowID = "wf-saved"
	if err := svc.validateInput(in); err == nil || !strings.Contains(err.Error(), "workflow_version_id") {
		t.Fatalf("missing workflow_version_id error = %v", err)
	}
	in.WorkflowVersionID = "wf-saved:v2"
	if err := svc.validateInput(in); err != nil {
		t.Fatalf("saved workflow input rejected: %v", err)
	}
}

func TestScheduledRunRecordsDispatchAndFailureStatus(t *testing.T) {
	svc, root, spy := scheduledFixture(t, Task{
		ID: "task-1", RootID: "scheduled-root", Name: "nightly", Enabled: true,
		WorkflowID: "wf-saved", WorkflowVersionID: "wf-saved:v2",
	})
	ctx := context.Background()
	if _, err := svc.RunNow(ctx, root.ID, "task-1"); err != nil {
		t.Fatalf("accepted RunNow: %v", err)
	}
	dispatched, err := svc.findTask(root.ID, "task-1")
	if err != nil {
		t.Fatalf("reload dispatched task: %v", err)
	}
	if dispatched.LastRunAt == nil || dispatched.LastSuccessAt != nil || dispatched.LastError != "" {
		t.Fatalf("dispatch status = last_run:%v last_success:%v error:%q", dispatched.LastRunAt, dispatched.LastSuccessAt, dispatched.LastError)
	}

	spy.err = errors.New("workflow run failed")
	if _, err := svc.RunNow(ctx, root.ID, "task-1"); err == nil || !strings.Contains(err.Error(), "workflow run failed") {
		t.Fatalf("failed RunNow error = %v", err)
	}
	failed, err := svc.findTask(root.ID, "task-1")
	if err != nil {
		t.Fatalf("reload failed task: %v", err)
	}
	if failed.LastRunAt == nil || failed.LastRunAt.Before(*dispatched.LastRunAt) {
		t.Fatalf("failed dispatch must record last_run: before=%v after=%v", dispatched.LastRunAt, failed.LastRunAt)
	}
	if failed.LastSuccessAt != nil {
		t.Fatalf("dispatch failure must not mark success: last_success=%v", failed.LastSuccessAt)
	}
	if !strings.Contains(failed.LastError, "workflow run failed") {
		t.Fatalf("failure not recorded: last_error=%q", failed.LastError)
	}
}

func TestScheduledTasksUseNoDynamicGraph(t *testing.T) {
	// 调度层只能转发 workflow_id + version_id；图谱必须来自已保存版本。
	forbidden := []string{"WorkflowDefinition", "MigrateTaskToWorkflowRun", "CreateWorkflowRunAndSetEngine", "json.RawMessage"}
	var joined strings.Builder
	for path, src := range scheduledSourceFiles(t) {
		code := stripLineComments(src)
		joined.WriteString(code)
		for _, token := range forbidden {
			if strings.Contains(code, token) {
				t.Fatalf("%s 含动态图谱构造入口 %q", path, token)
			}
		}
	}
	if !strings.Contains(joined.String(), "RunSavedWorkflow(") {
		t.Fatal("调度层没有 RunSavedWorkflow 转发入口")
	}
}
