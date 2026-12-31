package mindfs

import (
	"errors"
	"fmt"
	"testing"
)

func TestControlReceiptOriginalAnswer(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	seq := 2
	p := projectCloseoutProposal{Ref: f.ref, Decision: "decision", Kind: "control_run", Args: projectCloseoutArgs{TaskID: f.tasks["task-a"], RunID: f.runID, ActionSeq: &seq, Control: &projectRunControl{Mode: "answer", AskID: "ask", Answers: map[string]string{"q": "yes"}}}}
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO pending_asks(id,root_id,task_id,runflow_id,node_id,source,kind,session_key,tool_call_id,questions_json,status,answer_json,answer_claim_token,answer_claimed_by,answer_delivered_at,created_at,updated_at) VALUES(?,?,?,?,?,'node','question','session','tool','[{"id":"q","allowFreeText":true}]','delivered','{"values":{"q":{"freeText":"yes"}}}',?,'router','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, "ask", p.Ref.RootID, p.Args.TaskID, p.Args.RunID, "build", fmt.Sprintf("router-answer-ask:%s:%d", p.actionID(), seq))
	must(t, err, "insert answer")
	r := projectActionResume{store: f.store}
	if err = r.verifyControlReceipt(ctx, p); err != nil {
		t.Fatal(err)
	}
	act, err := f.svc.ActivityServiceForRoot(p.Ref.RootID)
	must(t, err, "activity")
	task := Task{ID: p.Args.TaskID, RootID: p.Ref.RootID}
	action := RouterAction{Seq: seq, AskID: "ask", Answers: p.Args.Control.Answers}
	if err = act.applyRouteAnswerAsk(ctx, &RouterDecision{ID: p.actionID()}, task, nil, nil, action); err != nil {
		t.Fatal(err)
	}
	if err = act.applyRouteAnswerAsk(ctx, &RouterDecision{ID: "other"}, task, nil, nil, action); err == nil {
		t.Fatal("accepted another answerer")
	}
	for _, mutation := range []string{"answer_claim_token='other'", "answer_claimed_by='user'", "runflow_id='other'", "answer_json='{\"values\":{\"q\":{\"freeText\":\"no\"}}}'"} {
		t.Run(mutation, func(t *testing.T) {
			tx, e := f.store.db.BeginTx(ctx, nil)
			must(t, e, "begin")
			defer tx.Rollback()
			_, e = tx.ExecContext(ctx, "UPDATE pending_asks SET "+mutation+" WHERE id='ask'")
			must(t, e, "mutate") /* use store outside transaction after commit below */
			must(t, tx.Commit(), "commit")
			if e = r.verifyControlReceipt(ctx, p); !errors.Is(e, ErrProjectActionSubmitUnknown) {
				t.Fatalf("mismatch accepted: %v", e)
			}
			_, e = f.store.db.ExecContext(ctx, `UPDATE pending_asks SET answer_claim_token=?, answer_claimed_by='router',runflow_id=?,answer_json='{"values":{"q":{"freeText":"yes"}}}' WHERE id='ask'`, fmt.Sprintf("router-answer-ask:%s:%d", p.actionID(), seq), p.Args.RunID)
			must(t, e, "restore")
		})
	}
}

func TestControlReceiptOriginalLedger(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	must(t, ensureProjectInterruptSchema(ctx, f.store.db), "interrupt schema")
	seq := 3
	p := projectCloseoutProposal{Ref: f.ref, Decision: "decision", Kind: "control_node", Args: projectCloseoutArgs{TaskID: f.tasks["task-a"], RunID: f.runID, NodeRunID: "node-closeout", ActionSeq: &seq, Operation: "interrupt"}}
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_interrupt_actions(root_id,task_id,decision_id,action_seq,action_kind,body_hash,node_id,runflow_node_id,session_key,binding_version,execution_gen,process_generation,state,result_message,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,1,1,1,'delivered','interrupted','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, p.Ref.RootID, p.Args.TaskID, p.actionID(), seq, RouterActionInterruptNode, projectInterruptBodyHash(""), "build", p.Args.NodeRunID, "session")
	must(t, err, "insert ledger")
	r := projectActionResume{store: f.store}
	if err = r.verifyControlReceipt(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{"state='failed'", "state='stale'", "result_message='queued'", "session_key=''", "node_id='other'", "body_hash='bad'"} {
		_, err = f.store.db.ExecContext(ctx, "UPDATE project_interrupt_actions SET "+mutation)
		must(t, err, "mutate")
		if err = r.verifyControlReceipt(ctx, p); !errors.Is(err, ErrProjectActionSubmitUnknown) {
			t.Fatalf("%s accepted: %v", mutation, err)
		}
		_, err = f.store.db.ExecContext(ctx, `UPDATE project_interrupt_actions SET state='delivered',result_message='interrupted',session_key='session',node_id='build',body_hash=?`, projectInterruptBodyHash(""))
		must(t, err, "restore")
	}
	p.Args.Operation = "send"
	p.Args.Instruction = "do this"
	_, err = f.store.db.ExecContext(ctx, `UPDATE project_interrupt_actions SET action_kind=?,body_hash=?,result_message='queued'`, RouterActionSendToNode, projectInterruptBodyHash("do this"))
	must(t, err, "send ledger")
	if err = r.verifyControlReceipt(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Args.Instruction = "other"
	if err = r.verifyControlReceipt(ctx, p); !errors.Is(err, ErrProjectActionSubmitUnknown) {
		t.Fatalf("wrong body accepted: %v", err)
	}
}

func TestControlReceiptQueuedSend(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	seq := 4
	p := projectCloseoutProposal{Ref: f.ref, Decision: "decision", Kind: "control_node", Args: projectCloseoutArgs{TaskID: f.tasks["task-a"], RunID: f.runID, NodeRunID: "node-closeout", ActionSeq: &seq, Operation: "send", Instruction: "instruction"}}
	id := commentQueueID(fmt.Sprintf("route-send:%s:%d", p.actionID(), seq))
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO message_queue(id,root_id,task_id,runflow_id,target_kind,node_id,node_run_id,target_session_key,binding_version,body,idempotency_key,created_at) VALUES(?,?,?,?,'node','build',?,'session',1,?,'key','2026-01-01T00:00:00Z')`, id, p.Ref.RootID, p.Args.TaskID, p.Args.RunID, p.Args.NodeRunID, p.Args.Instruction)
	must(t, err, "queue")
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO runflow_events(run_id,seq,type,node_id,node_run_id,payload_json,created_at) VALUES(?,1000,?,'build',?,?, '2026-01-01T00:00:00Z')`, p.Args.RunID, correctionQueued, p.Args.NodeRunID, fmt.Sprintf(`{"delivery_id":%q,"execution_gen":1}`, id))
	must(t, err, "event")
	r := projectActionResume{store: f.store}
	must(t, ensureProjectInterruptSchema(ctx, f.store.db), "ledger")
	if err = r.verifyControlReceipt(ctx, p); !errors.Is(err, ErrProjectActionSubmitUnknown) {
		t.Fatal("queue without original ledger accepted")
	}
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO project_interrupt_actions(root_id,task_id,decision_id,action_seq,action_kind,body_hash,node_id,runflow_node_id,session_key,binding_version,execution_gen,process_generation,state,result_message,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,1,1,1,'delivering','','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, p.Ref.RootID, p.Args.TaskID, p.actionID(), seq, RouterActionSendToNode, projectInterruptBodyHash(p.Args.Instruction), "build", p.Args.NodeRunID, "session")
	must(t, err, "original send")
	if err = r.verifyControlReceipt(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{"body='other'", "node_run_id='other'", "target_session_key=''", "target_session_key='other'", "binding_version=2"} {
		_, err = f.store.db.ExecContext(ctx, "UPDATE message_queue SET "+mutation+" WHERE id=?", id)
		must(t, err, "mutate")
		if err = r.verifyControlReceipt(ctx, p); !errors.Is(err, ErrProjectActionSubmitUnknown) {
			t.Fatalf("%s accepted: %v", mutation, err)
		}
		_, err = f.store.db.ExecContext(ctx, `UPDATE message_queue SET body=?,node_run_id=?,target_session_key='session',binding_version=1 WHERE id=?`, p.Args.Instruction, p.Args.NodeRunID, id)
		must(t, err, "restore")
	}
	for _, mutation := range []string{"execution_gen=2", "state='failed'", "body_hash='other'"} {
		_, err = f.store.db.Exec("UPDATE project_interrupt_actions SET " + mutation)
		must(t, err, "mutate ledger")
		if err = r.verifyControlReceipt(ctx, p); !errors.Is(err, ErrProjectActionSubmitUnknown) {
			t.Fatalf("mismatched ledger accepted: %s", mutation)
		}
		_, err = f.store.db.Exec("UPDATE project_interrupt_actions SET state='delivering',execution_gen=1,body_hash=?", projectInterruptBodyHash(p.Args.Instruction))
		must(t, err, "reset")
	}
}
