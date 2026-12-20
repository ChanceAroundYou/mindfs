package kanban

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// EnsureOutboxTables 与 WP-01 migrateComments 必须用同一份 continue_requests canonical DDL。
//
// 两处都是 CREATE TABLE IF NOT EXISTS：谁先执行谁定表结构。如果 outbox 这侧还写
// id 主键，一旦它在 migrate 之前跑（或将来被单独调用），表就没有 request_id 列，
// A1 留言、A3 队列与启动恢复全部按 request_id 查询 → 一律报 no such column。
func TestEnsureOutboxTablesMatchesCanonicalContinueRequestsSchema(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "raw.db"))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer db.Close()
	if err := EnsureOutboxTables(ctx, db); err != nil {
		t.Fatalf("EnsureOutboxTables: %v", err)
	}
	// 只按 canonical 列写一行：有 request_id 才可能成功。
	if _, err := db.ExecContext(ctx,
		`INSERT INTO continue_requests(request_id, task_id, comment_id, status, created_at, updated_at)
		 VALUES ('cr-raw','t1','c1','recorded','x','x')`); err != nil {
		t.Fatalf("insert by request_id: %v", err)
	}
	var got string
	if err := db.QueryRowContext(ctx,
		`SELECT request_id FROM continue_requests WHERE request_id='cr-raw'`).Scan(&got); err != nil {
		t.Fatalf("select by request_id: %v", err)
	}
	if got != "cr-raw" {
		t.Fatalf("request_id=%q, want cr-raw", got)
	}
}

// 留言队列只有一个写入口：PostComment 同事务写 continue_requests + outbox_items，
// 重复提交同一条留言保持幂等。已删除的 WP-03 RecordComment 路径不能再回来。
func TestPostCommentIsTheSingleQueueWriter(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-single-writer-task", "wf-single-writer-run", workflowCommentTestGraph)
	in := PostCommentInput{TaskID: run.TaskID, CommentID: "c1", Author: "user", Role: "user", Body: "继续", Type: "user_message"}
	if _, _, err := store.PostComment(ctx, in); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	if _, _, err := store.PostComment(ctx, in); err != nil {
		t.Fatalf("PostComment replay: %v", err)
	}
	var requests, items int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM continue_requests WHERE task_id=?`, run.TaskID).Scan(&requests); err != nil {
		t.Fatalf("count requests: %v", err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_items WHERE task_id=?`, run.TaskID).Scan(&items); err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	if requests != 1 || items != 1 {
		t.Fatalf("queue rows = %d requests / %d outbox, want exactly one of each", requests, items)
	}
}
