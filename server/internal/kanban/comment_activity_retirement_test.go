package kanban

import (
	"context"
	"testing"
	"time"
)

// SetWorkflowCommentStatus 是投递链路给新留言绑目标的活路径，不得再回写已退役的
// task_activities；历史行即使碰巧同 id 也必须保持原样。
func TestWorkflowCommentStatusDoesNotMutateLegacyActivityRows(t *testing.T) {
	ctx := context.Background()
	store, queue := newMessageQueueTestStore(t)
	runID, nodeID := seedCommentAttempt(t, store, "task-1", "nr-new", "sess-new")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO task_activities (id, task_id, root_id, type, author, role, body, run_id, node_run_id, created_at, updated_at)
VALUES ('c-legacy', 'task-1', 'root-1', 'comment', 'user', 'user', 'historical body', 'old-run', 'old-node', ?, ?)`,
		now, now); err != nil {
		t.Fatalf("seed legacy activity: %v", err)
	}
	if _, _, err := queue.Enqueue(ctx, QueuedMessage{
		ID: commentQueueID("c-legacy"), RootID: "root-1", TaskID: "task-1",
		RunflowID: runID, TargetKind: MessageTargetNode, NodeID: nodeID,
		TargetSessionKey: "sess-old", Body: "historical body",
		IdempotencyKey: commentQueueKey("c-legacy"), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("enqueue comment: %v", err)
	}
	if err := store.SetWorkflowCommentStatus(ctx, "task-1", "c-legacy", ContinueRequestNeedsUser, "nr-new", "sess-new"); err != nil {
		t.Fatalf("SetWorkflowCommentStatus: %v", err)
	}
	var run, node string
	if err := store.db.QueryRowContext(ctx,
		`SELECT run_id, node_run_id FROM task_activities WHERE id='c-legacy'`).Scan(&run, &node); err != nil {
		t.Fatal(err)
	}
	if run != "old-run" || node != "old-node" {
		t.Fatalf("legacy activity mutated: run=%q node=%q", run, node)
	}
	rows, err := queue.ListPending(ctx, "task-1")
	if err != nil || len(rows) != 1 || rows[0].TargetSessionKey != "sess-new" || rows[0].State != MessageStateNeedsUser {
		t.Fatalf("retargeted queue = %+v err=%v", rows, err)
	}
}
