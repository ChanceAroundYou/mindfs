package kanban

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// execLegacyArgs 是给升级前存量库造行的最小帮手。
func execLegacyArgs(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("legacy insert: %v\n%s", err, query)
	}
}

// seedLegacyComment 往旧 continue_requests 里塞一行升级前的留言。
func seedLegacyComment(t *testing.T, db *sql.DB, requestID, taskID, commentID, nodeRunID, sessionKey, message, status string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	execLegacyArgs(t, db, `INSERT INTO continue_requests (request_id, task_id, comment_id, root_id,
		node_run_id, session_key, message, author, workflow_choice, status, created_at, updated_at)
		VALUES (?, ?, ?, 'root-a', ?, ?, ?, 'alice', 'empty', ?, ?, ?)`,
		requestID, taskID, commentID, nodeRunID, sessionKey, message, status, now, now)
}

// G-WTQ：存量库的 continue_requests / outbox_items 必须在 schema 迁移里排空进
// message_queue，然后整张删掉。留一张没人读的影子表，等于把「用户说过什么」
// 和「系统投没投出去」两件事都丢掉。
func TestMigrateTaskSchemaDrainsLegacyCommentRowsIntoMessageQueue(t *testing.T) {
	realMigrate(t)
	db := openSchemaTestDB(t, filepath.Join(t.TempDir(), "legacy-messages.db"))
	for _, stmt := range []string{legacyDrillTasksDDL, legacyDrillActivitiesDDL, legacyDrillOutboxDDL, legacyDrillWorkflowDDL} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed legacy ddl: %v", err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	execLegacyArgs(t, db, `INSERT INTO tasks (id, task_number, root_id, task_template_id, task_template_name,
		template_snapshot_json, current_stage_index, status, created_at, updated_at, name, task_stages_json)
		VALUES ('task-legacy', 1, 'root-a', '', '', '{}', 0, 'pending', ?, ?, 'task-legacy', '[]')`, now, now)
	// 已绑定节点的那条留言要能反查到真实的历史 attempt。
	execLegacyArgs(t, db, `INSERT INTO workflow_node_runs (id, run_id, node_id, session_key, status, created_at, updated_at)
		VALUES ('nr-legacy-2', 'run-1', 'build', 'sess-build-2', 'running', ?, ?)`, now, now)

	seedLegacyComment(t, db, "req-bound", "task-legacy", "c-bound", "nr-legacy-2", "sess-build-2", "继续", "queued")
	seedLegacyComment(t, db, "req-router", "task-legacy", "c-router", "", "", "还没定目标", "queued")
	seedLegacyComment(t, db, "req-done", "task-legacy", "c-done", "nr-legacy-2", "sess-build-2", "投过了", "consumed")

	if err := MigrateTaskSchema(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, table := range []string{"continue_requests", "outbox_items"} {
		if schemaTableExists(t, db, table) {
			t.Errorf("retired table %s still present after migration", table)
		}
	}

	ctx := context.Background()
	queue := NewMessageQueueStore(db)
	msg, err := queue.findByIdempotencyKey(ctx, "task-legacy", "node:c-bound")
	if err != nil {
		t.Fatalf("bound comment not drained: %v", err)
	}
	if msg.TargetKind != MessageTargetNode || msg.NodeID != "build" ||
		msg.TargetSessionKey != "sess-build-2" || msg.Body != "继续" || msg.State != MessageStateQueued {
		t.Fatalf("bound comment = %#v", msg)
	}
	router, err := queue.findByIdempotencyKey(ctx, "task-legacy", "comment:c-router")
	if err != nil {
		t.Fatalf("unbound comment not drained to the router lane: %v", err)
	}
	if router.TargetKind != MessageTargetRouter || router.Body != "还没定目标" {
		t.Fatalf("unbound comment = %#v", router)
	}
	// 已经投出去的不再进队列：重复投递比丢失更糟。
	if _, err := queue.findByIdempotencyKey(ctx, "task-legacy", "node:c-done"); err == nil {
		t.Fatal("consumed comment was requeued")
	}
	// 幂等：第二次启动不重建旧表、不报错。
	if err := MigrateTaskSchema(db); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

// 只剩孤儿 outbox_items（continue_requests 已被删过）时不排空、也不留表。
func TestMigrateTaskSchemaRetiresOrphanOutboxTable(t *testing.T) {
	realMigrate(t)
	db := openSchemaTestDB(t, filepath.Join(t.TempDir(), "orphan-outbox.db"))
	for _, stmt := range []string{legacyDrillTasksDDL, legacyDrillActivitiesDDL, legacyDrillOutboxDDL} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed legacy ddl: %v", err)
		}
	}
	if _, err := db.Exec(`DELETE FROM continue_requests`); err != nil {
		t.Fatalf("clear continue_requests: %v", err)
	}
	if err := MigrateTaskSchema(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if schemaTableExists(t, db, "outbox_items") {
		t.Fatal("outbox_items still present")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM message_queue`).Scan(&n); err != nil {
		t.Fatalf("count message_queue: %v", err)
	}
	if n != 0 {
		t.Fatalf("message_queue = %d rows, want 0（没有 continue_requests 就没有排空来源）", n)
	}
}
