package kanban

import (
	"context"
	"database/sql"
	"strings"
)

// DeliverNextNode delivers one committed FIFO head. The scheduler holds the
// current node binding and session lease through the acknowledgement. The
// receiver uses the queue ID to resolve retries after an interrupted ack.
func (q *MessageQueueStore) DeliverNextNode(ctx context.Context, exec WorkflowNodeExecution, version int64, sender WorkflowCommentSender) (bool, error) {
	if q == nil || sender == nil || exec.Node.Kind != NodeKindAgent || exec.Node.ID != exec.NodeRun.NodeID || strings.TrimSpace(exec.NodeRun.SessionKey) == "" {
		return false, messageQueueInvalid("bound agent node required")
	}
	if _, tx := q.exec.(*sql.Tx); tx {
		return false, messageQueueInvalid("cannot deliver from an uncommitted transaction")
	}
	target := MessageTarget{TaskID: exec.Task.ID, Kind: MessageTargetNode, RunflowID: exec.NodeRun.RunID, NodeID: exec.Node.ID, SessionKey: exec.NodeRun.SessionKey, BindingVersion: version}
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
