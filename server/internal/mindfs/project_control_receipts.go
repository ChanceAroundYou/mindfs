package mindfs

import (
	"context"
	"fmt"
	"strings"
)

// verifyControlReceipt reads only the original durable effect. A queued send
// proves enqueueing, not that the worker consumed or executed the instruction.
func (r *projectActionResume) verifyControlReceipt(ctx context.Context, p projectCloseoutProposal) error {
	unknown := func() error {
		return fmt.Errorf("%w: control receipt missing or mismatched", ErrProjectActionSubmitUnknown)
	}
	if r == nil || r.store == nil || r.store.db == nil || p.Args.ActionSeq == nil || p.Ref.RootID == "" || p.Args.TaskID == "" || p.Args.RunID == "" {
		return unknown()
	}
	if p.Kind == "control_run" {
		c := p.Args.Control
		if c == nil || c.Mode != "answer" || c.AskID == "" {
			return unknown()
		}
		ask, err := NewPendingAskStore(r.store.db).GetPendingAsk(ctx, c.AskID)
		if err != nil || ask.RunflowID != p.Args.RunID || ask.NodeID == "" || ask.AnswerDeliveredAt == nil {
			return unknown()
		}
		action := RouterAction{Seq: *p.Args.ActionSeq, AskID: c.AskID, Answers: c.Answers}
		if matchRouteAnswerReceipt(ask, &RouterDecision{ID: p.actionID()}, Task{RootID: p.Ref.RootID, ID: p.Args.TaskID}, action) != nil {
			return unknown()
		}
		return nil
	}
	if p.Kind != "control_node" || (p.Args.Operation != "send" && p.Args.Operation != "interrupt") || p.Args.NodeRunID == "" {
		return unknown()
	}
	actionID := p.actionID()
	rec, err := scanProjectInterruptAction(r.store.db.QueryRowContext(ctx, `SELECT `+projectInterruptColumns+` FROM project_interrupt_actions WHERE root_id=? AND task_id=? AND decision_id=? AND action_seq=?`, p.Ref.RootID, p.Args.TaskID, actionID, *p.Args.ActionSeq))
	// The ledger stores the original execution binding even after the current
	// node's generation and session have changed.
	valid := err == nil && rec.RootID == p.Ref.RootID && rec.TaskID == p.Args.TaskID && rec.DecisionID == actionID && rec.ActionSeq == *p.Args.ActionSeq && rec.RunflowNodeID == p.Args.NodeRunID && rec.NodeID != "" && rec.SessionKey != "" && rec.BindingVersion >= 0 && rec.ExecutionGen >= 0 && rec.ProcessGeneration > 0
	var target bool
	if valid {
		err = r.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_nodes n JOIN runflows f ON f.id=n.run_id JOIN tasks t ON t.id=f.task_id WHERE n.id=? AND n.run_id=? AND n.node_id=? AND f.task_id=? AND t.root_id=?)`, rec.RunflowNodeID, p.Args.RunID, rec.NodeID, p.Args.TaskID, p.Ref.RootID).Scan(&target)
		valid = err == nil && target
	}
	if p.Args.Operation == "interrupt" {
		if valid && rec.ActionKind == string(RouterActionInterruptNode) && rec.BodyHash == projectInterruptBodyHash("") && rec.State == ProjectInterruptStateDelivered && rec.ResultMessage == "interrupted" {
			return nil
		}
		return unknown()
	}
	body := strings.TrimSpace(p.Args.Instruction)
	if body == "" {
		return unknown()
	}
	if !valid || rec.ActionKind != string(RouterActionSendToNode) || rec.BodyHash != projectInterruptBodyHash(body) {
		return unknown()
	}
	if rec.State == ProjectInterruptStateDelivered && rec.ResultMessage == "queued" {
		return nil
	}
	// A transactionally committed queue row and queued event also cover a crash
	// between enqueueing and marking the action ledger delivered.
	if rec.State != ProjectInterruptStateDelivering {
		return unknown()
	}
	id := commentQueueID(fmt.Sprintf("route-send:%s:%d", actionID, *p.Args.ActionSeq))
	var queued bool
	err = r.store.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM message_queue m JOIN runflow_events e ON e.run_id=m.runflow_id AND e.node_id=m.node_id AND e.node_run_id=m.node_run_id
 WHERE m.id=? AND m.root_id=? AND m.task_id=? AND m.runflow_id=? AND m.node_run_id=? AND m.target_kind='node'
 AND m.target_session_key=? AND m.binding_version=? AND m.node_id=? AND m.body=? AND e.type=? AND json_valid(e.payload_json)
 AND json_extract(e.payload_json,'$.delivery_id')=m.id AND json_extract(e.payload_json,'$.execution_gen')=?)`,
		id, p.Ref.RootID, p.Args.TaskID, p.Args.RunID, p.Args.NodeRunID, rec.SessionKey, rec.BindingVersion, rec.NodeID, body, correctionQueued, rec.ExecutionGen).Scan(&queued)
	if err == nil && queued {
		return nil
	}
	return unknown()
}
