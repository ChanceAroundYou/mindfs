package kanban

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

// setupLocalDraftActivityService 造一个「控制面库为空、只有本地草稿库」的执行节点，
// 等价于 worker 上的数据面。
func setupLocalDraftActivityService(t *testing.T) (*activityServiceFixture, *WorkflowStore) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	tasks, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = tasks.Close() })
	if _, err := tasks.CreateTask(ctx,
		Task{ID: "task-1", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "event-1", TaskID: "task-1", Type: "created"},
	); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	dir := t.TempDir()
	control := NewWorkflowStoreFile(dir, "workflows.json")
	local := NewWorkflowStoreFile(dir, "workflows.local.json")
	mirror := NewWorkflowStoreFile(dir, "workflows.mirror.json")
	svc := NewActivityService(tasks, control, NewWorkflowRecommender(control, nil))
	svc.SetWorkflowSources(local, mirror)

	broadcast := &recordingActivityBroadcaster{}
	svc.SetBroadcaster(broadcast)
	return &activityServiceFixture{
		service:   svc,
		tasks:     tasks,
		workflows: control,
		root:      root,
		broadcast: broadcast,
	}, local
}

func TestDraftVersionDispatchSnapshotsGraph(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	graph := wfDef(wfNode("draft-node", NodeKindAgent))
	if _, err := local.CreateDraft(ctx, "wf-local", "", "tester", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}

	ref := "wf-local:draft-r1"
	_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "跑草稿", CommentWorkflowChoiceSpecified, &ref, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if agentAct.ID == "" {
		t.Fatal("agent activity missing")
	}

	run, err := f.tasks.RunflowForTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}
	if run.Version != ref {
		t.Fatalf("run version = %q, want %q", run.Version, ref)
	}
	if len(run.Graph.Nodes) != 1 || run.Graph.Nodes[0].ID != "draft-node" {
		t.Fatalf("run graph = %#v, want draft snapshot", run.Graph)
	}

	// 草稿升版不能改写在跑/已建的 run 快照。
	if _, err := local.UpdateDraft(ctx, "wf-local", "r1", "tester", wfDef(wfNode("changed-node", NodeKindAgent))); err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}
	reloaded, err := f.tasks.RunflowForTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("RunflowForTask after draft change: %v", err)
	}
	if len(reloaded.Graph.Nodes) != 1 || reloaded.Graph.Nodes[0].ID != "draft-node" {
		t.Fatalf("run graph mutated by draft update: %#v", reloaded.Graph)
	}
}

func TestDraftVersionRefFailsAfterDraftAdvances(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if _, err := local.CreateDraft(ctx, "wf-local", "", "tester", wfDef(wfNode("a", NodeKindAgent))); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := local.UpdateDraft(ctx, "wf-local", "r1", "tester", wfDef(wfNode("b", NodeKindAgent))); err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}

	ref := "wf-local:draft-r1"
	_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "跑旧草稿", CommentWorkflowChoiceSpecified, &ref, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	stored := waitFinishedActivity(t, f.service, agentAct.ID, ActivityStatusFailed)
	if stored.Summary != ErrVersionNotFound.Error() {
		t.Fatalf("summary = %q, want %q", stored.Summary, ErrVersionNotFound.Error())
	}
	if run, runErr := f.tasks.RunflowForTask(ctx, "task-1"); runErr == nil && run != nil {
		t.Fatalf("no run expected for stale draft ref, got %#v", run)
	}
}

// 显式指定版本解析失败必须可见：即便节点完全没有工作流库，回合也落可见失败。
func TestSpecifiedChoiceMissingVersionDoesNotFallBackDirect(t *testing.T) {
	ctx := context.Background()
	f, _ := setupLocalDraftActivityService(t)
	ref := "missing-workflow:v9"

	_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "继续", CommentWorkflowChoiceSpecified, &ref, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	stored := waitFinishedActivity(t, f.service, agentAct.ID, ActivityStatusFailed)
	if stored.Summary != ErrVersionNotFound.Error() {
		t.Fatalf("summary = %q, want %q", stored.Summary, ErrVersionNotFound.Error())
	}
}

func TestRouterLaunchLocalDraft(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if _, err := local.CreateDraft(ctx, "wf-local", "", "tester", wfDef(wfNode("draft-node", NodeKindAgent))); err != nil {
		t.Fatal(err)
	}
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	action := RouterAction{Kind: RouterActionRunWorkflow, Seq: 1, VersionID: "wf-local:draft-r1"}
	for _, bad := range []RouterAction{{VersionID: "wf-local:draft-r2"}, {WorkflowID: "other", VersionID: action.VersionID}} {
		if _, err := f.service.resolveRouteWorkflowVersion(ctx, task, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	d := &RouterDecision{ID: "dec-local", TaskID: task.ID}
	if err := f.service.applyRouteRunWorkflow(ctx, d, task, nil, &routeApplyState{}, action); err != nil {
		t.Fatal(err)
	}
	run, err := f.tasks.RunflowForTask(ctx, task.ID)
	if err != nil || run.Version != action.VersionID || len(run.Graph.Nodes) != 1 || run.Graph.Nodes[0].ID != "draft-node" {
		t.Fatalf("draft snapshot: %+v %v", run, err)
	}
}
