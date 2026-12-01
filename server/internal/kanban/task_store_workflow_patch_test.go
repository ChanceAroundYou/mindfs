package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

func newRunGraphEditFixture(t *testing.T, graph WorkflowDefinition) (*TaskStore, *WorkflowRun) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if _, err := store.CreateTask(ctx, Task{ID: "task-1", RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "e1", TaskID: "task-1", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &WorkflowRun{
		ID: "run-1", TaskID: "task-1", Revision: 1, Graph: graph,
		NodeStates: map[string]string{}, NodeOutputs: map[string]map[string]any{},
		SelectedRoutes: map[string]string{}, LoopState: map[string]*LoopState{}, LoopExitExpr: map[string]string{},
	}
	if err := store.CreateWorkflowRunAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateWorkflowRunAndSetEngine: %v", err)
	}
	return store, run
}

// 运行图是已绑定快照：补丁新提交的节点参数里出现 {param.*}（无论合法名还是
// 畸形片段）都必须拒绝，提示作者写具体值。
func TestApplyWorkflowRunPatchRejectsParameterPlaceholderInNodeParams(t *testing.T) {
	ctx := context.Background()
	store, run := newRunGraphEditFixture(t, wfDef(wfNode("a", NodeKindAgent)))

	for _, prompt := range []string{"在 {param.project_path} 修复", "畸形 {param.} 片段"} {
		patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
			patchNodeOp("op-add", "add_node", WorkflowNode{ID: "b", Kind: NodeKindNotify, Params: map[string]any{"message": prompt}}),
		}}
		_, _, err := store.ApplyWorkflowRunPatch(ctx, "task-1", run.ID, run.Revision, patch)
		if err == nil {
			t.Fatalf("patch with %q should be rejected on a bound run graph", prompt)
		}
		var patchErr *WorkflowPatchError
		if !errors.As(err, &patchErr) {
			t.Fatalf("error = %T, want *WorkflowPatchError", err)
		}
		issue, ok := issueFor(patchErr.Issues, "op-add")
		if !ok || !strings.Contains(issue.Message, "运行图是已绑定快照") {
			t.Fatalf("issues = %+v, want bound-snapshot message", patchErr.Issues)
		}
	}
}

// 完整图编辑同样只检查新增或改动的节点；未改动的节点即使带字面量也不再回头
// 判定（它本来就是运行图的一部分）。
func TestEditWorkflowRunGraphRejectsParameterPlaceholderInChangedNode(t *testing.T) {
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("a", NodeKindAgent, map[string]any{"prompt": "在 {param.project_path} 修复"}))
	store, run := newRunGraphEditFixture(t, graph)

	// 原样提交：a 未改动，不能因为历史字面量而失败。
	unchanged := cloneGraph(graph)
	if err := store.EditWorkflowRunGraph(ctx, run.ID, run.Revision, unchanged); err != nil {
		t.Fatalf("unchanged graph should be accepted: %v", err)
	}
	reloaded, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}

	changed := cloneGraph(reloaded.Graph)
	changed.Nodes[0].Params["prompt"] = "在 {param.worktree_path} 再试"
	err = store.EditWorkflowRunGraph(ctx, run.ID, reloaded.Revision, changed)
	if err == nil {
		t.Fatal("changed node with parameter placeholder should be rejected")
	}
	if !strings.Contains(err.Error(), "运行图是已绑定快照") {
		t.Fatalf("error = %v, want bound-snapshot message", err)
	}

	added := cloneGraph(reloaded.Graph)
	added.Nodes = append(added.Nodes, wfNodeWithParams("b", NodeKindNotify, map[string]any{"message": "见 {param.input}"}))
	if err := store.EditWorkflowRunGraph(ctx, run.ID, reloaded.Revision, added); err == nil || !strings.Contains(err.Error(), "运行图是已绑定快照") {
		t.Fatalf("new node with parameter placeholder error = %v, want bound-snapshot rejection", err)
	}
}
