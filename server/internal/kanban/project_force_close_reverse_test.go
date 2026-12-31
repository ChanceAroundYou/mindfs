package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Model a control approved against the already cancelled target, whose outcome
// then became unknown. The original operation is intentionally parameterized.
func forgedReverseCancelledFixture(t *testing.T, operation string) (*lcCloseoutFixture, PendingAsk) {
	t.Helper()
	f, a, _ := orphanedNodeControl(t)
	ctx := t.Context()
	_, err := f.store.ReplaceAcceptanceItems(ctx, a.TaskID, f.runID, []AcceptanceItemInput{{Text: "existing", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}})
	must(t, err, "existing acceptance")
	run, err := projectBoundRun(ctx, f.store, a.TaskID)
	must(t, err, "run")
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "node")
	snap, err := loadProjectActionSnapshotFrom(ctx, f.store.db, a.DecisionID)
	must(t, err, "snapshot")
	var p projectCloseoutProposal
	must(t, json.Unmarshal([]byte(snap.Payload), &p), "decode")
	p.Args.Operation = operation
	blob, err := json.Marshal([]any{run.ID, run.Revision, row.ID, row.NodeID, row.Status, row.PendingReason, row.ExecutionGen, row.BindingVersion, row.SessionKey, row.WorktreeID})
	must(t, err, "stamp")
	p.Stamp = projectPayloadHash(string(blob))
	payload, err := json.Marshal(p)
	must(t, err, "snapshot")
	_, err = f.store.db.ExecContext(ctx, `UPDATE project_action_snapshots SET payload_json=? WHERE request_id=?`, string(payload), a.DecisionID)
	must(t, err, "save snapshot")
	_, err = f.store.db.ExecContext(ctx, `UPDATE pending_asks SET action_precondition_json=json_set(action_precondition_json,'$.snapshot_hash',?), execution_claimed_at=?, execution_unknown_at=? WHERE id=?`, projectPayloadHash(string(payload)), time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339Nano), a.ID)
	must(t, err, "ask")
	_, err = f.store.db.ExecContext(ctx, `UPDATE project_task_cutover_claims SET created_at=? WHERE effect_id=?`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), a.ActionPayload["action_id"])
	must(t, err, "claim")
	return f, a
}

// Create a real decision and approval against an already cancelled node, then
// simulate loss after both durable execution claims without dispatching it.
func reverseCancelledFixture(t *testing.T, operation string, priorSeal ...bool) (*lcCloseoutFixture, PendingAsk) {
	t.Helper()
	return reverseCancelledAfter(t, operation, nil, priorSeal...)
}

func reverseCancelledAfter(t *testing.T, operation string, prepare func(*lcCloseoutFixture, *Runflow, RunflowNode), priorSeal ...bool) (*lcCloseoutFixture, PendingAsk) {
	t.Helper()
	ctx := t.Context()
	f := newLCCloseout(t)
	_, err := f.store.ReplaceAcceptanceItems(ctx, f.tasks["task-a"], f.runID, []AcceptanceItemInput{{Text: "existing", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}})
	must(t, err, "existing acceptance")
	_, err = f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='running',execution_gen=3,session_key='session-A' WHERE id='node-closeout'`)
	must(t, err, "running")
	run, err := projectBoundRun(ctx, f.store, f.tasks["task-a"])
	must(t, err, "run")
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "node")
	if prepare != nil {
		prepare(f, run, row)
		run, err = projectBoundRun(ctx, f.store, f.tasks["task-a"])
		must(t, err, "retried run")
		row, err = f.store.RunflowNodeByID(ctx, "node-closeout")
		must(t, err, "retried node")
	}
	if len(priorSeal) > 0 && priorSeal[0] {
		scope := StopScope{ScopeID: "terminal:" + f.tasks["task-a"], RootID: f.rootID, TaskID: f.tasks["task-a"], Kind: stopScopeKindTerminal, State: StopScopeStateSealed, Terminal: true, TerminalStatus: StatusSuccess, Actor: "operator", Reason: "old completion", ResultJSON: "{}"}
		must(t, writeStopScope(ctx, f.store.db, scope), "old seal")
		_, err = f.svc.abortWorkflowAttemptForStopScope(ctx, f.store, row, scope.ScopeID)
		if !errors.Is(err, ErrStopScopeSealed) {
			t.Fatalf("old seal: %v", err)
		}
		must(t, reconcileInterruptedTerminalScope(context.Background(), f.store, scope.TaskID), "park")
	} else {
		ok, err := f.store.CancelRunflowNodeProjected(ctx, run, row, "independent cancellation")
		if err != nil || !ok {
			t.Fatalf("cancel: %v %v", ok, err)
		}
	}

	card := f.controlCard(t, operation)
	must(t, f.svc.SetProjectDialogActionPilot(nil), "owner")
	_, err = f.svc.BindProjectTask(ctx, f.rootID, card.TaskID, 2, f.svc.ApprovalUser())
	must(t, err, "owner binding")
	a := claimResume(t, f.life, card)
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, a.TaskID)
	must(t, err, "cutover")
	snap, err := loadProjectActionSnapshot(ctx, f.store, a.DecisionID)
	must(t, err, "snapshot")
	var p projectCloseoutProposal
	must(t, json.Unmarshal([]byte(snap.Payload), &p), "proposal")
	_, err = NewProjectOwnership(f.store, p.Ref.NodeID, nil).WriteProjectDecision(ctx, p.Ref, ProjectDecisionWrite{DecisionID: p.Decision, RequestID: p.Decision + ":decision", ExpectedVersion: p.Version, Kind: "project_" + p.Kind, PayloadJSON: snap.Payload})
	must(t, err, "decision")
	action := a.ActionPayload["action_id"].(string)
	_, err = f.store.ProjectCutover().ClaimExecution(ctx, ProjectCutoverClaimRequest{RootID: f.rootID, TaskID: a.TaskID, Binding: state.Binding, ExpectedGeneration: state.Generation, Side: ProjectCutoverSideProject, EffectID: action})
	must(t, err, "claim")
	err = settleCutoverExecution(ctx, f.store, state, action, ProjectCutoverSideProject, ProjectCutoverOutcomeUnknown, "", f.runID)
	must(t, err, "unknown claim")
	_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "lost result")
	must(t, err, "unknown approval")
	a, err = f.life.GetTaskApproval(ctx, a.ID)
	must(t, err, "approval")
	return f, a
}

func TestForceCloseReverseCancelledControl(t *testing.T) {
	for _, op := range []string{"resume", "reconcile"} {
		t.Run(op, func(t *testing.T) {
			f, a := reverseCancelledFixture(t, op)
			reply, err := forceCloseInvoke(t, f, "task-a", nil)
			if err != nil || !reply.Processed {
				t.Fatalf("reverse cancellation: %+v %v", reply, err)
			}
			after, err := f.life.GetTaskApproval(t.Context(), a.ID)
			must(t, err, "approval")
			if after.Status != PendingAskStatusExecutionUnknown {
				t.Fatal("approval changed")
			}
			var state, payload string
			must(t, f.store.db.QueryRowContext(t.Context(), `SELECT state FROM project_task_cutover_claims WHERE effect_id=?`, a.ActionPayload["action_id"]).Scan(&state), "claim")
			must(t, f.store.db.QueryRowContext(t.Context(), `SELECT payload_json FROM task_events WHERE task_id=? AND type='project_disposition'`, a.TaskID).Scan(&payload), "audit")
			items, err := f.store.ListAcceptanceItems(t.Context(), a.TaskID, f.runID)
			must(t, err, "acceptance")
			if len(items) != 1 || items[0].Status != AcceptanceStatusOpen {
				t.Fatal("acceptance promoted")
			}
			if state != "unknown" || !strings.Contains(payload, "cancellation_before_claims") {
				t.Fatalf("state %s audit %s", state, payload)
			}
		})
	}
}

func TestForceCloseReverseCancelledGuards(t *testing.T) {
	for name, query := range map[string]string{
		"decision kind":        `UPDATE project_decisions SET kind='project_control_run' WHERE kind='project_control_node'`,
		"decision request":     `UPDATE project_decisions SET request_id='other' WHERE kind='project_control_node'`,
		"decision payload":     `UPDATE project_decisions SET payload_json='{}' WHERE kind='project_control_node'`,
		"restart":              `UPDATE runflow_nodes SET status='running' WHERE id='node-closeout'`,
		"generation":           `UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id='node-closeout'`,
		"binding":              `UPDATE runflow_nodes SET binding_version=binding_version+1 WHERE id='node-closeout'`,
		"session":              `UPDATE runflow_nodes SET session_key='other' WHERE id='node-closeout'`,
		"replacement run":      `UPDATE task_execution_engines SET runflow_id='other-run' WHERE engine='workflow'`,
		"pending reason":       `UPDATE runflow_nodes SET pending_reason='changed' WHERE id='node-closeout'`,
		"worktree":             `UPDATE runflow_nodes SET worktree_id='other' WHERE id='node-closeout'`,
		"revision":             `UPDATE runflows SET revision=revision+1`,
		"unknown before claim": `UPDATE pending_asks SET execution_unknown_at='2000-01-01T00:00:00Z' WHERE action_kind='project.control_node'`,
		"equal claim":          `UPDATE pending_asks SET execution_claimed_at=(SELECT created_at FROM runflow_events WHERE type='node_cancelled' LIMIT 1) WHERE action_kind='project.control_node'`,
		"between claims":       `UPDATE project_task_cutover_claims SET created_at='2000-01-01T00:00:00Z' WHERE state='unknown'`,
	} {
		t.Run(name, func(t *testing.T) {
			f, a := reverseCancelledFixture(t, "reconcile")
			_, err := f.store.db.ExecContext(t.Context(), query)
			must(t, err, "mutate")
			task, err := f.store.GetTask(t.Context(), a.TaskID)
			must(t, err, "task")
			if _, err = forceCloseIdle(t.Context(), f.svc, f.store, task); err == nil {
				t.Fatal("unsafe close")
			}
		})
	}
	for _, op := range []string{"send", "interrupt"} {
		t.Run(fmt.Sprintf("operation_%s", op), func(t *testing.T) {
			f, a := forgedReverseCancelledFixture(t, op)
			task, err := f.store.GetTask(t.Context(), a.TaskID)
			must(t, err, "task")
			if _, err = forceCloseIdle(t.Context(), f.svc, f.store, task); err == nil {
				t.Fatal("unsafe close")
			}
		})
	}
}

func TestForceCloseReverseCancelledLaterEvents(t *testing.T) {
	for _, typ := range []string{"node_restored", "node_status_set", "node_requeued", "node_queued", "node_retried", "node_started", "node_session_bound", "node_worktree_bound"} {
		t.Run(typ, func(t *testing.T) {
			f, a := reverseCancelledFixture(t, "reconcile")
			_, err := f.store.db.ExecContext(t.Context(), `INSERT INTO runflow_events(run_id,seq,type,node_id,node_run_id,created_at) SELECT run_id,(SELECT max(seq)+1 FROM runflow_events WHERE run_id=e.run_id),?,node_id,node_run_id,created_at FROM runflow_events e WHERE type='node_cancelled' LIMIT 1`, typ)
			must(t, err, "later event")
			task, err := f.store.GetTask(t.Context(), a.TaskID)
			must(t, err, "task")
			if _, err = forceCloseIdle(t.Context(), f.svc, f.store, task); err == nil {
				t.Fatal("later node event accepted")
			}
		})
	}
}

func TestForceCloseReverseCancelledExtraUnknown(t *testing.T) {
	f, a := reverseCancelledFixture(t, "reconcile")
	_, err := f.store.db.ExecContext(t.Context(), `INSERT INTO pending_asks(id,task_id,root_id,source,kind,status,action_kind,created_at,updated_at) VALUES('extra',?,?,'action_gate','approval','execution_unknown','project.control_run','2020','2020')`, a.TaskID, a.RootID)
	must(t, err, "extra unknown")
	task, err := f.store.GetTask(t.Context(), a.TaskID)
	must(t, err, "task")
	if _, err = forceCloseIdle(t.Context(), f.svc, f.store, task); err == nil {
		t.Fatal("extra unknown accepted")
	}
}

func TestForceCloseReverseCancelledDrift(t *testing.T) {
	f, a := reverseCancelledFixture(t, "reconcile")
	task, err := f.store.GetTask(t.Context(), a.TaskID)
	must(t, err, "task")
	if _, err = forceCloseIdle(t.Context(), f.svc, f.store, task); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	_, err = f.store.db.ExecContext(t.Context(), `UPDATE runflow_nodes SET session_key='changed' WHERE id='node-closeout'`)
	must(t, err, "drift")
	tx, err := f.store.db.BeginTx(t.Context(), nil)
	must(t, err, "transaction")
	_, checkErr := cancelledTargetControls(t.Context(), tx, task, f.svc.ApprovalUser())
	must(t, tx.Rollback(), "rollback")
	if checkErr == nil {
		t.Fatal("transaction accepted drift")
	}
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err == nil && reply.Processed {
		t.Fatal("drift accepted")
	}
	task, err = f.store.GetTask(t.Context(), a.TaskID)
	must(t, err, "task")
	if task.ArchivedAt != "" {
		t.Fatal("archived despite drift")
	}
}

// A restart followed by a second cancellation can restore every stamped field;
// the earlier cancellation still makes the provenance ambiguous.
func TestForceCloseReverseCancelledRestartThenCancel(t *testing.T) {
	f, a := reverseCancelledFixture(t, "reconcile")
	ctx := t.Context()
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO runflow_events(run_id,seq,type,node_id,node_run_id,created_at) SELECT run_id,(SELECT max(seq)+1 FROM runflow_events WHERE run_id=e.run_id),'node_started',node_id,node_run_id,'2021-01-01T00:00:00Z' FROM runflow_events e WHERE type='node_cancelled' LIMIT 1`)
	must(t, err, "restart")
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO runflow_events(run_id,seq,type,node_id,node_run_id,created_at) SELECT run_id,(SELECT max(seq)+1 FROM runflow_events WHERE run_id=e.run_id),'node_cancelled',node_id,node_run_id,'2022-01-01T00:00:00Z' FROM runflow_events e WHERE type='node_cancelled' LIMIT 1`)
	must(t, err, "recancel")
	_, err = f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET finished_at='2022-01-01T00:00:00Z' WHERE id='node-closeout'`)
	must(t, err, "finish")
	task, err := f.store.GetTask(ctx, a.TaskID)
	must(t, err, "task")
	if _, err = forceCloseIdle(ctx, f.svc, f.store, task); err == nil {
		t.Fatal("restart and recancellation accepted")
	}
}

func TestForceCloseReverseCancelledConflictingEvidence(t *testing.T) {
	for _, alignDecision := range []bool{false, true} {
		t.Run(fmt.Sprintf("matching_decision_%v", alignDecision), func(t *testing.T) {
			f, a := forgedReverseCancelledFixture(t, "reconcile")
			if alignDecision {
				_, err := f.store.db.ExecContext(t.Context(), `UPDATE project_decisions SET payload_json=(SELECT payload_json FROM project_action_snapshots WHERE request_id=?) WHERE decision_id=(SELECT decision_id FROM project_action_snapshots WHERE request_id=?)`, a.DecisionID, a.DecisionID)
				must(t, err, "align decision to forged snapshot")
			}
			task, err := f.store.GetTask(t.Context(), a.TaskID)
			must(t, err, "task")
			_, err = forceCloseIdle(t.Context(), f.svc, f.store, task)
			want := "decision_mismatch"
			if alignDecision {
				want = "unexpected_delivery_ledger"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("conflicting evidence: %v", err)
			}
		})
	}
}

func TestForceCloseReverseCancelledPriorSeal(t *testing.T) {
	f, a := reverseCancelledFixture(t, "reconcile", true)
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err != nil || !reply.Processed {
		t.Fatalf("prior seal and reverse cancellation: %+v %v", reply, err)
	}
	var count int
	must(t, f.store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM task_events WHERE task_id=? AND type='project_prior_terminal_seal'`, a.TaskID).Scan(&count), "prior audit")
	if count != 1 {
		t.Fatalf("prior seal audit=%d", count)
	}
}
