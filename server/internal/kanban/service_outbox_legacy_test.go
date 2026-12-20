package kanban

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// newOutbox 建一个临时库上的 TaskStore + 只读 OutboxService，供恢复测试使用。
func newOutbox(t *testing.T) (*TaskStore, *OutboxService) {
	t.Helper()
	root := fs.NewRootInfo("outbox-test-root", "outbox-test-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, &OutboxService{Store: store}
}

// recordLegacyCommentForTest 复刻已删除的 WP-03 写路径（continue_requests +
// node_runs 影子行 + outbox item）。只给恢复/兼容测试造升级前的存量数据用；
// 生产写入口只有 TaskStore.PostComment。
func (o *OutboxService) recordLegacyCommentForTest(ctx context.Context, rec ContinueRequestRecord) (ContinueRequestRecord, error) {
	if err := EnsureOutboxTables(ctx, o.Store.db); err != nil {
		return ContinueRequestRecord{}, err
	}
	rec.Status = OutboxRecorded
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = fmt.Sprintf("cr-%s-%s", rec.TaskID, rec.CommentID)
	}
	now := nowUTC()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	_, err := o.Store.db.ExecContext(ctx, `
INSERT INTO continue_requests(request_id, task_id, comment_id, root_id, node_run_id, session_key, message, author, workflow_choice, status, prev_attempt_id, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.ID, rec.TaskID, rec.CommentID, rec.RootID, rec.RunflowNodeID, rec.SessionKey,
		rec.Message, rec.Author, rec.WorkflowChoice, rec.Status, rec.PrevAttemptID,
		rec.CreatedAt.Format(time.RFC3339Nano), rec.UpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return ContinueRequestRecord{}, err
	}
	if strings.TrimSpace(rec.RunflowNodeID) != "" {
		if _, err := o.Store.db.ExecContext(ctx, `
INSERT OR IGNORE INTO node_runs(id, task_id, root_id, session_key, status, attempt, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?)`,
			rec.RunflowNodeID, rec.TaskID, rec.RootID, rec.SessionKey, OutboxActive,
			1, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			return ContinueRequestRecord{}, err
		}
	}
	if _, err := o.Store.db.ExecContext(ctx, `
INSERT OR IGNORE INTO outbox_items(id, task_id, request_id, node_run_id, session_key, message, status, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?)`,
		"ob-"+rec.ID, rec.TaskID, rec.ID, rec.RunflowNodeID, rec.SessionKey, rec.Message,
		OutboxRecorded, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		return ContinueRequestRecord{}, err
	}
	return rec, nil
}
