package kanban

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"mindfs/server/internal/fs"
)

// Workflow/Runflow 持久化契约（2026-12-17 Runflow 改造 Task 1）：
// Workflow 是控制面静态定义（原地保存 / 另存为新 ID）；Runflow 是数据面运行
// 快照（TaskStore），从 Workflow 深拷贝，各自独立演化。

func TestWorkflowStoreSavesInPlaceAndSaveAsDoesNotInherit(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	graph := wfDef(wfNode("a", NodeKindAgent))

	first, err := store.SaveWorkflow(ctx, "", "", "workflow-contract", "tester", graph)
	if err != nil {
		t.Fatalf("save workflow: %v", err)
	}
	if first.ID == "" || first.Revision != "r1" || !reflect.DeepEqual(first.Graph, graph) {
		t.Fatalf("first workflow = %#v", first)
	}

	updated, err := store.SaveWorkflow(ctx, first.ID, first.Revision, "workflow-contract", "tester", wfDef(wfNode("a", NodeKindAgent), wfNode("b", NodeKindAgent)))
	if err != nil {
		t.Fatalf("save in place: %v", err)
	}
	if updated.ID != first.ID || updated.Revision != "r2" || len(updated.Graph.Nodes) != 2 {
		t.Fatalf("updated workflow = %#v", updated)
	}

	// 过期 CAS：baseRevision 停在 r1 必须被拒绝，不能覆盖 r2。
	if _, err := store.SaveWorkflow(ctx, first.ID, first.Revision, "workflow-contract", "tester", graph); !errors.Is(err, ErrWorkflowRevisionConflict) {
		t.Fatalf("stale save err=%v, want revision conflict", err)
	}

	// 另存为：新 ID、r1，与来源没有任何继承关系（定义里没有来源字段可继承）。
	savedAs, err := store.SaveWorkflow(ctx, "", "", "workflow-contract", "tester", updated.Graph)
	if err != nil {
		t.Fatalf("save as: %v", err)
	}
	if savedAs.ID == updated.ID || savedAs.Revision != "r1" || len(savedAs.Graph.Nodes) != 2 {
		t.Fatalf("save-as workflow = %#v", savedAs)
	}
}

func TestWorkflowRunSnapshotDoesNotMutateWorkflow(t *testing.T) {
	ctx := context.Background()
	wstore := newWorkflowStore(t.TempDir())
	graph := wfDef(wfNode("a", NodeKindAgent))
	workflow, err := wstore.SaveWorkflow(ctx, "", "", "snapshot-workflow", "tester", graph)
	if err != nil {
		t.Fatalf("save workflow: %v", err)
	}

	root := fs.NewRootInfo("snapshot-root", "snapshot-root", t.TempDir())
	tstore, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer tstore.Close()
	if _, err := tstore.CreateTask(ctx, Task{ID: "snapshot-task", RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "snapshot-event", TaskID: "snapshot-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	run, err := tstore.CreateWorkflowRunFromWorkflow(ctx, "snapshot-task", workflow)
	if err != nil {
		t.Fatalf("create run from workflow: %v", err)
	}
	if run.WorkflowID != workflow.ID || !reflect.DeepEqual(run.Graph, graph) || run.Revision != 1 {
		t.Fatalf("run = %#v", run)
	}

	// Runflow 编辑只动快照，不得回流静态定义。
	run.Graph.Nodes = append(run.Graph.Nodes, wfNode("b", NodeKindAgent))
	if err := tstore.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatalf("save run: %v", err)
	}
	stored, err := wstore.GetWorkflow(ctx, workflow.ID)
	if err != nil {
		t.Fatalf("get workflow: %v", err)
	}
	if len(stored.Graph.Nodes) != 1 {
		t.Fatalf("workflow mutated by run edit: %#v", stored)
	}
}

func TestCreateWorkflowRunConcurrentOnlyOneActive(t *testing.T) {
	root := fs.NewRootInfo("contract-root", "contract-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, err := store.CreateTask(ctx, Task{ID: "contract-task", RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "contract-event", TaskID: "contract-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	graph := wfDef(wfNode("a", NodeKindAgent))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			run := &WorkflowRun{ID: fmt.Sprintf("contract-run-%d", i), TaskID: "contract-task", Graph: graph}
			errs[i] = store.CreateWorkflowRunAndSetEngine(ctx, run)
		}(i)
	}
	wg.Wait()

	active := 0
	var rejected error
	for _, err := range errs {
		if err == nil {
			active++
		} else {
			rejected = err
		}
	}
	if active != 1 {
		t.Fatalf("active starts=%d errors=%v, want exactly 1", active, errs)
	}
	if !errors.Is(rejected, ErrTaskAlreadyWorkflow) {
		t.Fatalf("rejected err=%v, want ErrTaskAlreadyWorkflow", rejected)
	}
}
