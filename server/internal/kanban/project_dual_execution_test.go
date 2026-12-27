package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

type dualRunner struct {
	entered chan string
	exited  chan string
	release map[string]chan struct{}
}

func (r *dualRunner) EnsureWorkflowNodeSession(_ context.Context, e WorkflowNodeExecution) (string, error) {
	return "session-" + e.RunflowNode.ID, nil
}
func (r *dualRunner) RunWorkflowNode(ctx context.Context, e WorkflowNodeExecution) (WorkflowNodeResult, error) {
	id := e.RunflowNode.RunID
	r.entered <- id
	select {
	case <-r.release[id]:
	case <-ctx.Done():
	}
	r.exited <- id
	return WorkflowNodeResult{Outcome: WorkflowNodeDone}, nil
}

type dualResult struct {
	node RunflowNode
	err  error
}

func dualReceive(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("node event = %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for node event %q", want)
	}
}
func dualDone(t *testing.T, ch <-chan dualResult, status string) {
	t.Helper()
	select {
	case got := <-ch:
		if got.err != nil || got.node.Status != status {
			t.Fatalf("node result = %#v, err = %v; want %s", got.node, got.err, status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for node attempt")
	}
}

func TestProjectDualExecution(t *testing.T) {
	for _, tc := range []struct {
		name      string
		paths     string
		exclusive bool
		serial    bool
	}{{"same_exclusive", "same", true, true}, {"parent_child_default", "nested", false, true}, {"same_shared_default", "same", false, false}, {"independent", "separate", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			root := fs.NewRootInfo("dual-root", "dual-root", dir)
			store, err := NewTaskStore(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			svc := NewService(testRoots{root: root})
			svc.SetWriterGate(NewWriterGate())
			if tc.exclusive {
				svc.SetParallelMainTree(false)
			}
			node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "implement"}}
			runs := make([]*Runflow, 2)
			for i, id := range []string{"a", "b"} {
				path := filepath.Join(dir, "shared")
				if tc.paths == "separate" {
					path = filepath.Join(dir, id)
				}
				if tc.paths == "nested" && i == 1 {
					path = filepath.Join(path, "child")
				}
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
				task := Task{ID: "task-" + id, RootID: root.ID, Status: StatusPending, WorktreePath: path}
				if _, err := store.CreateTask(ctx, task, TaskEvent{ID: "event-" + id, TaskID: task.ID, Type: "created"}); err != nil {
					t.Fatal(err)
				}
				runs[i] = &Runflow{ID: "run-" + id, TaskID: task.ID, Revision: 1, Graph: WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}, Nodes: []WorkflowNode{node}}}
				if err := store.CreateRunflowAndSetEngine(ctx, runs[i]); err != nil {
					t.Fatal(err)
				}
			}
			runner := &dualRunner{entered: make(chan string, 2), exited: make(chan string, 2), release: map[string]chan struct{}{"run-a": make(chan struct{}), "run-b": make(chan struct{})}}
			svc.SetWorkflowNodeRunner(runner)
			attempt := func(c context.Context, run *Runflow) <-chan dualResult {
				done := make(chan dualResult, 1)
				go func() {
					n, err := svc.RunWorkflowNodeAttempt(c, store, run, node, workflowTopLevelNode(run, node))
					done <- dualResult{n, err}
				}()
				return done
			}
			aCtx, cancelA := context.WithCancel(ctx)
			defer cancelA()
			doneA := attempt(aCtx, runs[0])
			dualReceive(t, runner.entered, "run-a")
			doneB := attempt(ctx, runs[1])
			if tc.serial {
				// Wait for the second node to start in the ledger before checking the executor boundary.
				deadline := time.Now().Add(5 * time.Second)
				for {
					nr, err := store.RunflowNodeByID(ctx, workflowTopLevelNode(runs[1], node).ID)
					if err == nil && nr.Status == RunflowNodeRunning {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("second node never reached running state")
					}
					time.Sleep(10 * time.Millisecond)
				}
				select {
				case got := <-runner.entered:
					t.Fatalf("%s entered while first writer was active", got)
				case <-time.After(200 * time.Millisecond):
				}
				close(runner.release["run-a"])
				dualReceive(t, runner.exited, "run-a")
				dualReceive(t, runner.entered, "run-b")
				close(runner.release["run-b"])
				dualReceive(t, runner.exited, "run-b")
				dualDone(t, doneA, RunflowNodeSuccess)
				dualDone(t, doneB, RunflowNodeSuccess)
			} else {
				dualReceive(t, runner.entered, "run-b")
				if err := svc.cancelOpenRunflowNodes(ctx, root.ID, store, runs[0].ID, "operator"); err != nil {
					t.Fatal(err)
				}
				close(runner.release["run-a"])
				dualReceive(t, runner.exited, "run-a")
				// B stays inside its node after A is cancelled, then completes normally.
				select {
				case got := <-runner.exited:
					t.Fatalf("unexpected early exit: %s", got)
				default:
				}
				close(runner.release["run-b"])
				dualReceive(t, runner.exited, "run-b")
				dualDone(t, doneB, RunflowNodeSuccess)
				select {
				case <-doneA:
				case <-time.After(5 * time.Second):
					t.Fatal("cancelled attempt did not return")
				}
				cancelled, err := store.RunflowNodeByID(ctx, workflowTopLevelNode(runs[0], node).ID)
				if err != nil || cancelled.Status != RunflowNodeCancelled {
					t.Fatalf("cancelled node = %#v, err = %v", cancelled, err)
				}
			}
		})
	}
}
