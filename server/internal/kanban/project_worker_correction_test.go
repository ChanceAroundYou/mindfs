package kanban

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Use the actual executor, queue, approval lifecycle and retry driver. Only the
// external model is replaced. Its sole command writes a token in the fixture.
type correctionWorker struct {
	*scriptedWorkflowNodeRunner
	dir        string
	received   string
	deliveries int
}

func (w *correctionWorker) execute(prompt string) error {
	for _, line := range strings.Split(prompt, "\n") {
		if token, ok := strings.CutPrefix(line, "record "); ok {
			return os.WriteFile(filepath.Join(w.dir, "worker-result"), []byte(token), 0600)
		}
	}
	return errors.New("worker did not receive record instruction")
}

func (w *correctionWorker) SendWorkflowComment(_ context.Context, x WorkflowNodeExecution, body string) error {
	if x.DeliveryID == "" || x.RuntimeRootPath != w.dir || len(w.execs) != 1 || x.RunflowNode.Status != RunflowNodeSuccess ||
		x.RunflowNode.ID != w.execs[0].RunflowNode.ID || x.RunflowNode.SessionKey != w.execs[0].RunflowNode.SessionKey ||
		x.RunflowNode.ExecutionGen != w.execs[0].RunflowNode.ExecutionGen {
		return errors.New("continuation reached wrong worker")
	}
	w.received = x.DeliveryID
	w.deliveries++
	return w.execute(body)
}

func supervisionRun(t *testing.T, f *lcCloseoutFixture) *Runflow {
	t.Helper()
	ctx := t.Context()
	f.runID = "run-9fb7f9a5b9fa5258"
	node := wfNode("tiered_closeout", NodeKindAgent)
	node.Params["model"] = "sonnet"
	graph := wfDef(node)
	graph.Completion = nodeDoneContract()
	run := &Runflow{ID: f.runID, TaskID: f.tasks["task-a"], Revision: 1, Graph: graph}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "current run")
	return run
}

func TestProjectWorkerRunningCorrection(t *testing.T) {
	for _, op := range []string{"send", "interrupt"} {
		t.Run(op, func(t *testing.T) {
			f := newLCCloseout(t)
			run := supervisionRun(t, f)
			node := run.Graph.Nodes[0]
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			w := &correctionWorker{scriptedWorkflowNodeRunner: &scriptedWorkflowNodeRunner{}, dir: f.store.root.RootPath}
			f.svc.SetWorkflowNodeRunner(w)
			f.svc.SetWorkflowCommentSender(w)
			marker := newID("corrected")
			command := "record " + marker
			var queued string
			var interrupted bool
			const id = "run-9fb7f9a5b9fa5258:tiered_closeout::0"
			control := func(operation, instruction string) {
				a := f.request(t, "control_node", map[string]any{"node_run_id": id, "operation": operation, "instruction": instruction}, true)
				f.approve(t, a)
			}
			stop := errors.New("interrupted by controller")
			f.svc.SetWorkflowNodeCanceller(&lcRaceCanceller{onCancel: func(c context.Context, n RunflowNode) error {
				if _, ok := c.Deadline(); !ok || n.ID != id || n.Status != RunflowNodeRunning || n.SessionKey != w.execs[0].RunflowNode.SessionKey || interrupted {
					return errors.New("unexpected cancellation")
				}
				interrupted = true
				return nil
			}})
			w.onRun = func(x WorkflowNodeExecution) error {
				if x.RuntimeRootPath != w.dir || x.RunflowNode.ID != id || x.RunflowNode.Status != RunflowNodeRunning {
					return fmt.Errorf("unexpected worker %s %s", x.RunflowNode.ID, x.RunflowNode.Status)
				}
				if len(w.execs) > 1 {
					return w.execute(x.Prompt)
				}
				before, err := f.store.RunflowNodeByID(ctx, id)
				if err != nil || before.Status != RunflowNodeRunning || before.SessionKey != x.RunflowNode.SessionKey {
					return errors.New("worker not bound")
				}
				if op == "interrupt" {
					control("interrupt", "stop obsolete work")
					if !interrupted {
						return errors.New("worker did not observe interrupt")
					}
					return stop
				}
				control("send", command)
				pending, err := f.store.ListOpenWorkflowComments(ctx, run.TaskID)
				if err != nil || len(pending) != 1 || pending[0].Body != command || pending[0].RunflowNodeID != id || w.deliveries != 0 {
					return errors.New("expected queued correction only")
				}
				queued = pending[0].DeliveryID
				if _, err := os.Stat(filepath.Join(w.dir, "worker-result")); !os.IsNotExist(err) {
					return errors.New("premature execution")
				}
				t.Logf("running %s gen=%d queued=%s delivered=0 executed=0", id, before.ExecutionGen, queued)
				return nil
			}
			row, err := f.svc.RunWorkflowNodeAttempt(ctx, f.store, run, node, workflowTopLevelNode(run, node))
			if op == "interrupt" {
				if !errors.Is(err, stop) || row.Status != RunflowNodeFail {
					t.Fatalf("interrupt did not stop worker: %s %v", row.Status, err)
				}
				control("resume", command)
				must(t, f.svc.WaitRunflowIdle(ctx, f.rootID, run.TaskID), "resume")
				if len(w.execs) != 2 || w.execs[1].RunflowNode.ExecutionGen != row.ExecutionGen+1 || w.execs[1].RunflowNode.SessionKey != row.SessionKey || !strings.Contains(w.execs[1].Prompt, command) || w.deliveries != 0 {
					t.Fatalf("resume instruction missing or misdirected, attempts=%d", len(w.execs))
				}
			} else {
				must(t, err, "attempt")
				if queued == "" || w.received != queued || w.deliveries != 1 || interrupted {
					t.Fatal("missing or duplicate continuation")
				}
			}
			final, err := f.store.RunflowNodeByID(ctx, id)
			must(t, err, "final")
			pending, err := f.store.ListOpenWorkflowComments(ctx, run.TaskID)
			must(t, err, "queue")
			data, err := os.ReadFile(filepath.Join(w.dir, "worker-result"))
			if err != nil || string(data) != marker || len(pending) > 0 || final.Status != RunflowNodeSuccess {
				t.Fatalf("execution evidence mismatch status=%s open=%d err=%v", final.Status, len(pending), err)
			}
			if op == "interrupt" {
				later := final
				later.ExecutionGen++
				if strings.Contains(withProjectCorrection(later, ""), command) {
					t.Fatal("correction leaked into later generation")
				}
			}
			events, err := f.store.ListRunflowEvents(ctx, run.ID)
			must(t, err, "receipts")
			var receipts []string
			for _, ev := range events {
				if ev.RunflowNodeID != id {
					continue
				}
				switch ev.Type {
				case "node_correction_queued", "node_correction_delivered":
					if ev.Payload["delivery_id"] != queued || ev.Payload["execution_gen"] != float64(0) {
						t.Error("wrong correction receipt")
					}
					receipts = append(receipts, ev.Type)
				case WorkflowEventNodeStarted, WorkflowEventNodeSessionBound, WorkflowEventNodeSucceeded, WorkflowEventNodeFailed:
					if _, ok := ev.Payload["execution_gen"]; !ok {
						t.Errorf("missing generation for %s", ev.Type)
					}
				}
			}
			if op == "send" && strings.Join(receipts, ",") != "node_correction_queued,node_correction_delivered" {
				t.Errorf("correction receipts %v", receipts)
			}
			t.Logf("%s gen=%d interrupted=%v attempts=%d continuation=%s receipts=%v artifact matched", final.ID, final.ExecutionGen, interrupted, len(w.execs), w.received, receipts)
		})
	}
}
