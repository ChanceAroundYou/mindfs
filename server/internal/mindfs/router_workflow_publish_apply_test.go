package mindfs

import (
	"context"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

func TestApplySaveWorkflowRejectsIncompleteRun(t *testing.T) {
	store, svc, _, root := newWorkflowCommentFixture(t, "task-publish-incomplete", "run-publish-incomplete", twoAgentGraph())
	task, err := store.GetTask(context.Background(), "task-publish-incomplete")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	activity, err := svc.ActivityServiceForRoot(task.RootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	decision := &RouterDecision{ID: "decision-incomplete", TaskID: task.ID, RootID: task.RootID}
	err = activity.applyRouteSaveWorkflow(context.Background(), decision, task, publishAction(WorkflowScopeProject))
	if err == nil || !strings.Contains(err.Error(), "successful workflow run") {
		t.Fatalf("incomplete save error = %v, want successful-run guard", err)
	}
	if got := len(publishAsks(t, store, task.ID)); got != 0 {
		t.Fatalf("incomplete run created %d publish asks", got)
	}
	_ = root
}

func TestApplySaveWorkflowRejectsDynamicGraphOnLegacyTask(t *testing.T) {
	root := fs.NewRootInfo("dynamic-legacy-root", "dynamic-legacy-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.CreateTask(context.Background(), Task{ID: "task-dynamic-legacy", RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "created", TaskID: "task-dynamic-legacy", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	svc := NewService(testRoots{root: root})
	cleanupTestService(t, svc)
	svc.stores = map[string]*TaskStore{root.ID: store}
	svc.Workflows = NewWorkflowStoreAt(t.TempDir())
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	task, err := store.GetTask(context.Background(), "task-dynamic-legacy")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	err = activity.applyRouteSaveWorkflow(context.Background(), &RouterDecision{ID: "dynamic-legacy-decision"}, task, publishAction(WorkflowScopeProject))
	if err == nil || !strings.Contains(err.Error(), "dynamic graph requires") {
		t.Fatalf("dynamic legacy save error = %v", err)
	}
}

// Task 11 只允许「成功 Run」固化：失败、取消、运行中、待执行都必须显式拒绝，
// 且不能留下待批准卡或已发布版本。
func TestApplySaveWorkflowRejectsNonSuccessRunStatuses(t *testing.T) {
	cases := []struct {
		name  string
		state string
	}{
		{"failed", RunflowNodeFail},
		{"cancelled", RunflowNodeCancelled},
		{"running", RunflowNodeRunning},
		// 空状态在 ProjectStatusFromRun 里落进 default 分支，投影为 pending。
		{"pending", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, svc, run, _ := newWorkflowCommentFixture(t, "task-publish-"+tc.name, "run-publish-"+tc.name, twoAgentGraph())
			run.NodeStates = map[string]string{}
			for i, node := range run.Graph.Nodes {
				run.NodeStates[node.ID] = tc.state
				if i > 0 {
					run.NodeStates[node.ID] = RunflowNodeSkipped
				}
			}
			if err := store.SaveRunflow(context.Background(), run); err != nil {
				t.Fatalf("SaveRunflow: %v", err)
			}
			workflows := NewWorkflowStoreAt(t.TempDir())
			svc.Workflows = workflows
			task, err := store.GetTask(context.Background(), run.TaskID)
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			activity := publishActivityService(t, svc, task.RootID)
			err = activity.applyRouteSaveWorkflow(context.Background(), &RouterDecision{ID: "decision-" + tc.name}, task, publishAction(WorkflowScopeProject))
			if err == nil || !strings.Contains(err.Error(), "successful workflow run") {
				t.Fatalf("%s save error = %v", tc.name, err)
			}
			if got := len(publishAsks(t, store, task.ID)); got != 0 {
				t.Fatalf("%s run created %d publish asks", tc.name, got)
			}
			if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
				t.Fatalf("%s run published %d versions", tc.name, len(versions))
			}
		})
	}
}
