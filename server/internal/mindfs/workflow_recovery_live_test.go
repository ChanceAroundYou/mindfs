package mindfs

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestStartupLiveWithoutDriver(t *testing.T) {
	for _, which := range []string{"unknown", "done", "stale-event", "generation", "binding", "session", "cancel", "pause", "stop", "question", "approval", "live", "driver"} {
		t.Run(which, func(t *testing.T) {
			ctx := t.Context()
			old, root, db, task, run := newRuntimeHarness(t, agentGraph("work", "next"), "late")
			must(t, db.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
			n := startWorkflowAgentNode(t, db, run.ID, "work", "active-session")
			closeTestService(t, old)
			svc := NewService(testRoots{root: root})
			cleanupTestService(t, svc)
			svc.SetWriterGate(NewWriterGate())
			runner := newRuntimeRunner(-1)
			svc.SetWorkflowNodeRunner(runner)
			store, err := svc.taskStore(root.ID)
			must(t, err, "reopen")
			var active atomic.Bool
			active.Store(true)
			svc.SetSessionRunningProbe(func(key string) bool { return key == n.SessionKey && active.Load() })
			_, err = svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true})
			must(t, err, "startup")
			must(t, svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()), "active")
			got, err := store.RunflowNodeByID(ctx, n.ID)
			must(t, err, "read")
			if got.Status != RunflowNodeRunning {
				t.Fatalf("interrupted live row: %+v", got)
			}
			active.Store(false)
			inserted, err := svc.SettleSessionTurn(ctx, root.ID, TurnSettledInput{Owner: &n, SessionKey: n.SessionKey, TurnID: "late", Excerpt: "done", ToolCalls: 1})
			if err != nil || !inserted {
				t.Fatalf("settlement inserted=%v err=%v", inserted, err)
			}
			want := RunflowNodeRunning
			switch which {
			case "unknown":
				want = RunflowNodePending
			case "done", "stale-event":
				binding := n.BindingVersion
				want = RunflowNodeSuccess
				if which == "stale-event" {
					binding++
					want = RunflowNodePending
				}
				_, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: n.RunID, NodeID: n.NodeID, RunflowNodeID: n.ID, Type: WorkflowEventNodeAgentDone, Payload: map[string]any{"output": map[string]any{"summary": "verified"}, "execution_gen": n.ExecutionGen, "binding_version": binding, "session_key": n.SessionKey}})
			case "generation":
				_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id=?", n.ID)
			case "binding":
				_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET binding_version=binding_version+1 WHERE id=?", n.ID)
			case "session":
				_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET session_key='other' WHERE id=?", n.ID)
			case "cancel":
				_, err = store.CancelRunflowNode(ctx, n, "operator")
				want = RunflowNodeCancelled
			case "pause":
				err = store.UpdateTaskStatus(ctx, task.ID, StatusPending, false)
			case "stop":
				_, err = store.db.ExecContext(ctx, `INSERT INTO stop_scopes(scope_id,root_id,task_id,kind,state,terminal,terminal_status,created_at,updated_at) VALUES('stop',?,?,'terminal','sealed',1,'cancelled','now','now')`, root.ID, task.ID)
			case "question", "approval":
				in := pendingAskNodeQuestionInput()
				if which == "approval" {
					in = pendingAskApprovalInput()
				}
				in.TaskID, in.RunflowID, in.NodeID = task.ID, run.ID, n.NodeID
				_, err = NewPendingAskStore(store.db).CreatePendingAsk(ctx, in)
			case "live":
				svc.SetSessionLiveProbe(func(string) (SessionLiveState, bool) { return SessionLiveState{Active: true}, true })
			case "driver":
				svc.mu.Lock()
				svc.workflowDrives[workflowDriveKey(root.ID, task.ID)] = &workflowDrive{done: make(chan struct{})}
				svc.mu.Unlock()
			}
			must(t, err, "intervening change")
			errs := make(chan error, 4)
			for range 4 {
				go func() { errs <- svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()) }()
			}
			for range 4 {
				must(t, <-errs, "concurrent check")
			}
			must(t, svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()), "repeat")
			if which == "driver" {
				svc.mu.Lock()
				delete(svc.workflowDrives, workflowDriveKey(root.ID, task.ID))
				svc.mu.Unlock()
			}
			waitRuntimeIdle(t, svc, root.ID, task.ID)
			got, err = store.RunflowNodeByID(ctx, n.ID)
			must(t, err, "read")
			if got.Status != want {
				t.Fatalf("settled=%v status=%s pending_reason=%q calls=%d", inserted, got.Status, got.PendingReason, runner.calls())
			}
			evs, err := store.ListRunflowEvents(ctx, run.ID)
			must(t, err, "events")
			unknown, done := 0, 0
			for _, ev := range evs {
				if ev.RunflowNodeID != n.ID {
					continue
				}
				switch ev.Type {
				case WorkflowEventNodeUnknown:
					unknown++
				case WorkflowEventNodeSucceeded:
					done++
				}
			}
			if which == "done" {
				if done != 1 || unknown != 0 || runner.calls() != 1 || got.Output["summary"] != "verified" {
					t.Fatalf("success=%d unknown=%d calls=%d output=%v", done, unknown, runner.calls(), got.Output)
				}
				return
			}
			if runner.calls() != 0 || done != 0 {
				t.Fatalf("unexpected dispatch or success: %d %d", runner.calls(), done)
			}
			if want == RunflowNodePending {
				head, err := store.GetTask(ctx, task.ID)
				must(t, err, "head")
				if head.Status != StatusPending {
					t.Fatalf("head=%s", head.Status)
				}
				if unknown != 1 || got.PendingReason != RunflowNodePendingReasonRecoveryRequired || got.Output["reason"] != lateRecoveryReason || !workflowNodeParked(got.Output) {
					t.Fatalf("unknown=%d row=%+v", unknown, got)
				}
			} else if unknown != 0 {
				t.Fatalf("unexpected unknown events=%d", unknown)
			}
		})
	}
}
