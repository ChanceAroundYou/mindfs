package kanban

import (
	"context"
	"testing"
)

// publishTestUser 是审批类待办的归属用户：创建端（provider）与决议端
// （AnswerWorkflowPublishApproval 的 userID）必须一致，否则 CAS 拒绝越权。
const publishTestUser = "test-user"

func newPublishFixture(t *testing.T) (*TaskStore, *Service, Task, *WorkflowStore) {
	t.Helper()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-publish", "run-publish", twoAgentGraph())
	svc.SetApprovalUserProvider(func() string { return publishTestUser })
	run.NodeStates = map[string]string{}
	for _, node := range run.Graph.Nodes {
		run.NodeStates[node.ID] = RunflowNodeSuccess
	}
	if err := store.SaveRunflow(context.Background(), run); err != nil {
		t.Fatalf("mark publish fixture run successful: %v", err)
	}
	workflows := NewWorkflowStoreAt(t.TempDir())
	svc.Workflows = workflows
	task, err := store.GetTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	_ = root
	return store, svc, task, workflows
}

func publishActivityService(t *testing.T, svc *Service, rootID string) *ActivityService {
	t.Helper()
	activity, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	return activity
}

func publishGraph() WorkflowDefinition {
	return WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "locate", Name: "定位", Kind: NodeKindAgent, Params: map[string]any{"prompt": "找到问题"}},
			{ID: "fix", Name: "修复", Kind: NodeKindAgent, Params: map[string]any{"prompt": "{previous_input}"}},
		},
		Edges: []WorkflowEdge{{From: "locate", To: "fix"}},
	}
}

func publishAction(scope string) RouterAction {
	graph := publishGraph()
	return RouterAction{
		Kind:         RouterActionSaveWorkflow,
		WorkflowID:   "wf-review",
		WorkflowName: "代码复查",
		Scope:        scope,
		Graph:        &graph,
		Reason:       "这个任务反复用到同一套步骤",
	}
}

// publishAsks 返回任务下全部「固化进目录」审批待办（ActionKind workflow.publish）。
func publishAsks(t *testing.T, store *TaskStore, taskID string) []PendingAsk {
	t.Helper()
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(context.Background(), PendingAskFilter{
		Kind:   PendingAskKindApproval,
		TaskID: taskID,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	var out []PendingAsk
	for _, ask := range asks {
		if ask.ActionKind == PendingAskActionWorkflowPublish {
			out = append(out, ask)
		}
	}
	return out
}

func versionsOf(t *testing.T, store *WorkflowStore, workflowID string) []WorkflowVersion {
	t.Helper()
	all, err := store.ListVersions(context.Background())
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	var out []WorkflowVersion
	for _, v := range all {
		if v.WorkflowID == workflowID {
			out = append(out, v)
		}
	}
	return out
}
