package mindfs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestProjectObservedWorkerSelection(t *testing.T) {
	for _, mutation := range []string{"", "execution_gen=execution_gen+1", "binding_version=binding_version+1", "session_key='different'", "status='pending'"} {
		t.Run("same-revision-"+mutation, func(t *testing.T) {
			f := forceCloseFixture(t, "task-a")
			id := f.tasks["task-a"]
			turn := &ProjectContextTurn{}
			ctx := WithProjectContextTurn(t.Context(), turn)
			_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET status='running',execution_gen=3,session_key='active' WHERE id='node-closeout'")
			must(t, err, "setup")
			a := projectCloseoutArgs{TaskID: id, Operation: "interrupt", Instruction: "stop"}
			if applyCloseoutDefaults(ctx, f.svc, f.store, "control_node", &a) == nil {
				t.Fatal("unobserved target accepted")
			}
			a.RunID = ""
			run, err := projectBoundRun(ctx, f.store, id)
			must(t, err, "run")
			captureProjectWorker(ctx, f.store, id, run, map[string]any{})
			if mutation != "" {
				_, err = f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET "+mutation+" WHERE id='node-closeout'")
				must(t, err, "change worker")
			}
			err = applyCloseoutDefaults(ctx, f.svc, f.store, "control_node", &a)
			if mutation != "" {
				if !errors.Is(err, ErrProjectCutoverTargetMismatch) {
					t.Fatalf("stale worker: %v", err)
				}
				return
			}
			if err != nil || a.NodeRunID != "node-closeout" || a.RunID != run.ID {
				t.Fatalf("target=%+v err=%v", a, err)
			}
			if err := validateWorkerSnapshot(ctx, &observedWorker{}, id, readObservedWorker(ctx, id).stamp); !errors.Is(err, ErrProjectCutoverTargetMismatch) {
				t.Fatal("missed concurrent rebind")
			}
			run.Graph = wfDef(wfNode("build", NodeKindAgent), wfNode("future", NodeKindAgent))
			captureProjectWorker(ctx, f.store, id, run, map[string]any{})
			if readObservedWorker(ctx, id).node != "" {
				t.Fatal("implicit control available for multi-node graph")
			}
		})
	}
}

func TestProjectObservedWorkerBoundTool(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{&ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootPath: f.store.root.RootPath, RootInstance: f.ref.RootInstance, Capability: lcVerifiedReadCap()}})
	id := f.tasks["task-a"]
	_, err := f.store.db.ExecContext(t.Context(), "UPDATE runflow_nodes SET status='running',execution_gen=3,session_key='active' WHERE id='node-closeout'")
	must(t, err, "setup")
	c := &lcRaceCanceller{onCancel: func(context.Context, RunflowNode) error { return context.DeadlineExceeded }}
	f.svc.WorkflowNodeCancellerPort = c
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_tasks" {
				continue
			}
			raw, err := tool.Handler(ctx, []byte(`{"task":"`+id+`"}`))
			if err != nil || !strings.Contains(raw, `"single_worker":"node-closeout"`) {
				return fmt.Errorf("exact read %v %s", err, raw)
			}
		}
		for _, tool := range req.Tools {
			if tool.Name != "project_control_node" {
				continue
			}
			_, err := lcInvokeActionTool(ctx, tool, map[string]any{"task": id, "operation": "interrupt", "instruction": "stop"})
			if err == nil || c.count() != 1 {
				return fmt.Errorf("expected a single interrupted call, got %d %v", c.count(), err)
			}
			return nil
		}
		return errors.New("missing control tool")
	}
	f.postAndServe(t, "implicit-worker", "中断原节点")
}
