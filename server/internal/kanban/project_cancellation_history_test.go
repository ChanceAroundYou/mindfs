package kanban

import (
	"strings"
	"testing"
)

// The old cancel producer wrote only reason. Replay the actual cancel, in-place
// requeue, retry and cancel paths before obtaining the real unknown approval.
func cancelledTwice(t *testing.T) (*lcCloseoutFixture, PendingAsk) {
	t.Helper()
	ctx := t.Context()
	return reverseCancelledAfter(t, "reconcile", func(f *lcCloseoutFixture, run *Runflow, row RunflowNode) {
		row.ExecutionGen = 2
		_, e := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=2 WHERE id=?", row.ID)
		must(t, e, "gen2")
		_, err := f.store.db.ExecContext(ctx, `INSERT INTO runflow_events(run_id,seq,node_id,node_run_id,type,payload_json,created_at)
 VALUES (?,15,?,?,'node_queued','{"execution_gen":2}','2026-12-30T00:00:00Z')`, run.ID, row.NodeID, row.ID)
		must(t, err, "earlier history")
		_, err = f.store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: WorkflowEventNodeStarted, Payload: map[string]any{"execution_gen": 2}})
		must(t, err, "start")
		ok, err := f.store.CancelRunflowNodeProjected(ctx, run, row, "first")
		if !ok || err != nil {
			t.Fatalf("first cancellation %v %v", ok, err)
		}
		row, err = f.store.RunflowNodeByID(ctx, row.ID)
		must(t, err, "cancelled")
		_, err = f.store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: WorkflowEventRunResumed})
		must(t, err, "resume")
		next, ok, err := f.store.requeueNode(ctx, run, row, row, "")
		if !ok || err != nil {
			t.Fatalf("queue: %v %v", ok, err)
		}
		_, err = finishOrdinaryRetry(ctx, f.store, run, Task{ID: run.TaskID}, row, next, "retry", RouterSessionModeContinue)
		must(t, err, "retry")
		must(t, f.store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false), "park")
	})
}

func TestProjectCancellationHistory(t *testing.T) {
	f, a := cancelledTwice(t)
	ctx := t.Context()
	task, err := f.store.GetTask(ctx, a.TaskID)
	must(t, err, "task")
	controls, err := forceCloseIdle(ctx, f.svc, f.store, task)
	if err != nil || len(controls) != 1 || controls[0].Generation != 3 || controls[0].CancelSeq != 21 {
		t.Fatalf("seq17→19/20→21: %+v %v", controls, err)
	}
	var count int
	must(t, f.store.db.QueryRow("SELECT COUNT(*) FROM task_events WHERE type='project_disposition'").Scan(&count), "preflight")
	if count != 0 {
		t.Fatal("preflight wrote a disposition")
	}
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err != nil || !reply.Processed {
		t.Fatalf("explicit disposition: %+v %v", reply, err)
	}
	var audit, state string
	must(t, f.store.db.QueryRow("SELECT payload_json FROM task_events WHERE type='project_disposition'").Scan(&audit), "audit")
	must(t, f.store.db.QueryRow("SELECT state FROM project_task_cutover_claims WHERE effect_id=?", a.ActionPayload["action_id"]).Scan(&state), "claim")
	after, err := f.life.GetTaskApproval(ctx, a.ID)
	must(t, err, "ask")
	if after.Status != PendingAskStatusExecutionUnknown || state != "unknown" || !strings.Contains(audit, `"prior_cancel_seq":17`) || !strings.Contains(audit, `"cancel_seq":21`) {
		t.Fatalf("audit %s %s %s", audit, state, after.Status)
	}
	t.Logf("cancel seq17 (gen2) → queued/retried seq19/20 → cancel seq21 (gen3), approval=%s claim=%s", after.Status, state)
}

func TestProjectCancellationHistoryGuards(t *testing.T) {
	f, a := cancelledTwice(t)
	ctx := t.Context()
	task, err := f.store.GetTask(ctx, a.TaskID)
	must(t, err, "task")
	for _, tc := range []struct{ mutation, reason string }{
		{"payload_json='{}' WHERE seq=16", "cancellation_generation"},
		{"payload_json=json_set(payload_json,'$.execution_gen',3) WHERE seq=16", "cancellation_generation"},
		{"payload_json=json_set(payload_json,'$.execution_gen',3) WHERE seq=17", "cancellation_generation"},
		{`type='node_session_bound',payload_json='{"execution_gen":2,"session_key":"other"}' WHERE seq=16`, "cancellation_binding"},
		{"payload_json=json_remove(payload_json,'$.reason') WHERE seq=21", "cancellation_history"},
		{"node_run_id='other' WHERE seq=19", "cancellation_history"},
		{"payload_json=json_set(payload_json,'$.binding_version',5) WHERE seq=19", "cancellation_binding"},
		{"payload_json=json_set(payload_json,'$.previous_session_key','other') WHERE seq=19", "cancellation_binding"},
		{"payload_json=json_set(payload_json,'$.previous_status','fail') WHERE seq=19", "cancellation_history"},
		{"payload_json=json_set(payload_json,'$.execution_gen',2) WHERE seq=20", "cancellation_generation"},
		{"payload_json=json_set(payload_json,'$.session_mode','new') WHERE seq=20", "cancellation_binding"},
		{"type='node_started' WHERE seq=20", "cancellation_history"},
		{"payload_json=json_set(payload_json,'$.execution_gen',2) WHERE seq=21", "cancellation_generation"},
		{"created_at='2099-01-01T00:00:00Z' WHERE seq=20", "cancellation_order"},
	} {
		t.Run(tc.mutation, func(t *testing.T) {
			tx, err := f.store.db.BeginTx(ctx, nil)
			must(t, err, "tx")
			defer tx.Rollback()
			_, err = tx.Exec("UPDATE runflow_events SET " + tc.mutation)
			must(t, err, "mutation")
			_, err = cancelledTargetControls(ctx, tx, task, f.svc.ApprovalUser())
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("want %s got %v", tc.reason, err)
			}
		})
	}
}
