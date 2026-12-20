package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// DeliverNextNode delivers one committed FIFO head. The scheduler holds the
// current node binding and session lease through the acknowledgement. The
// receiver uses the queue ID to resolve retries after an interrupted ack.
func (q *MessageQueueStore) DeliverNextNode(ctx context.Context, exec WorkflowNodeExecution, version int64, sender WorkflowCommentSender) (bool, error) {
	if q == nil || sender == nil || exec.Node.Kind != NodeKindAgent || exec.Node.ID != exec.RunflowNode.NodeID || strings.TrimSpace(exec.RunflowNode.SessionKey) == "" {
		return false, messageQueueInvalid("bound agent node required")
	}
	if _, tx := q.exec.(*sql.Tx); tx {
		return false, messageQueueInvalid("cannot deliver from an uncommitted transaction")
	}
	target := MessageTarget{TaskID: exec.Task.ID, Kind: MessageTargetNode, RunflowID: exec.RunflowNode.RunID, NodeID: exec.Node.ID, SessionKey: exec.RunflowNode.SessionKey, BindingVersion: version}
	msg, err := q.NextPending(ctx, target)
	if err != nil || msg == nil {
		return false, err
	}
	if msg.RootID != exec.RootID {
		return false, messageQueueInvalid("root mismatch")
	}
	exec.DeliveryID = msg.ID
	if err := sender.SendWorkflowComment(ctx, exec, msg.Body); err != nil {
		return false, err
	}
	return q.ConfirmConsumed(ctx, msg.ID, target)
}

// Recovery scans only committed node messages whose originating attempt finished.
// The live sender and this scanner both re-read the queue under the node lock.
func (rs *RouterService) recoverNodeMessages(ctx context.Context) error {
	if rs.service == nil || rs.store == nil || rs.service.workflowCommentSender() == nil {
		return nil
	}
	rows, err := rs.store.db.QueryContext(ctx, `SELECT DISTINCT q.task_id,q.runflow_id,c.node_run_id
 FROM message_queue q JOIN tasks t ON t.id=q.task_id
 JOIN continue_requests c ON c.task_id=q.task_id AND q.idempotency_key='node:'||c.comment_id AND c.session_key=q.target_session_key
 JOIN workflow_node_runs n ON n.id=c.node_run_id AND n.run_id=q.runflow_id AND n.node_id=q.node_id AND n.binding_version=q.binding_version
 WHERE q.root_id=? AND q.target_kind=? AND c.status=? AND n.status=? AND t.archived_at='' AND t.status IN (?,?,?)`, rs.rootID, MessageTargetNode, ContinueRequestQueued, RunflowNodeSuccess, StatusPending, StatusRunning, StatusWaitingUser)
	if err != nil {
		return err
	}
	defer rows.Close()
	type item struct{ task, run, node string }
	var pending []item
	for rows.Next() {
		var i item
		if err := rows.Scan(&i.task, &i.run, &i.node); err != nil {
			return err
		}
		pending = append(pending, i)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	store, err := rs.service.taskStore(rs.rootID)
	if err != nil {
		return err
	}
	var failures []error
	for _, i := range pending {
		run, found, err := rs.service.runflowForTask(ctx, store, i.task)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !found || run.ID != i.run {
			continue
		}
		attempts, err := store.ListRunflowNodes(ctx, i.run)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, nr := range workflowLatestTopLevelRunflowNodes(attempts) {
			if nr.ID != i.node || nr.Status != RunflowNodeSuccess {
				continue
			}
			if err := rs.service.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, nr, nr.Status); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}
