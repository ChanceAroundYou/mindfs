package kanban

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// completed_at 是活动流唯一的终态排序键：已完成回复按完成时刻落位，其余按创建
// 时间；摘要/正文的后续 CAS 不能推进它，否则同一气泡会在列表里再移动一次。
func TestActivityStore_OrdersCompletedRepliesByCompletedAt(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	rows := []*TaskActivity{
		{ID: "user-1", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser, Body: "开始", CreatedAt: base},
		// 回复占位在回合开始时创建；已收口的提问卡按创建时间排在回复的完成时刻之前
		// （仍打开的提问卡会沉底，见 ListPinsOpenPromptsToBottom）。
		{ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent, Status: ActivityStatusCompleted, Body: "结果", CreatedAt: base.Add(time.Minute), CompletedAt: base.Add(3 * time.Minute)},
		{ID: "question-1", TaskID: "task-1", Type: ActivityTypeQuestion, Role: RoleAgent, Status: ActivityStatusCompleted, Body: "选哪个", CreatedAt: base.Add(2 * time.Minute), CompletedAt: base.Add(2 * time.Minute)},
	}
	for _, row := range rows {
		if err := store.Insert(ctx, row); err != nil {
			t.Fatalf("Insert %s: %v", row.ID, err)
		}
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := activityIDs(list)
	want := []string{"user-1", "question-1", "reply-1"}
	if !equalStrings(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	stored, err := store.Get(ctx, "reply-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !stored.CompletedAt.Equal(base.Add(3 * time.Minute)) {
		t.Fatalf("completed_at = %v, want %v", stored.CompletedAt, base.Add(3*time.Minute))
	}
}

// 摘要异步落地会推进 updated_at；排序必须仍用 completed_at，位置不动。
func TestActivityStore_SummaryUpdateDoesNotMoveCompletedReply(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)

	for _, row := range []*TaskActivity{
		{ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent, Status: ActivityStatusCompleted, Summary: "原文", Body: "原文", CreatedAt: base.Add(time.Minute), CompletedAt: base.Add(3 * time.Minute)},
		{ID: "question-1", TaskID: "task-1", Type: ActivityTypeQuestion, Role: RoleAgent, Status: ActivityStatusWaitingUser, Body: "选哪个", CreatedAt: base.Add(2 * time.Minute)},
	} {
		if err := store.Insert(ctx, row); err != nil {
			t.Fatalf("Insert %s: %v", row.ID, err)
		}
	}
	before, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List before: %v", err)
	}
	ok, err := store.ReplaceSummaryIfUnchanged(ctx, "reply-1", "原文", "压缩摘要")
	if err != nil || !ok {
		t.Fatalf("ReplaceSummaryIfUnchanged = %v, %v", ok, err)
	}
	after, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List after: %v", err)
	}
	if got, want := activityIDs(after), activityIDs(before); !equalStrings(got, want) {
		t.Fatalf("order after summary = %v, want unchanged %v", got, want)
	}
	stored, err := store.Get(ctx, "reply-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !stored.CompletedAt.Equal(base.Add(3 * time.Minute)) {
		t.Fatalf("summary update moved completed_at to %v", stored.CompletedAt)
	}
}

// 历史行没有 completed_at 时回落到 created_at，不能因为新列为空就排到最前。
func TestActivityStore_CompletedReplyFallsBackToCreatedAt(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	for _, row := range []*TaskActivity{
		{ID: "user-1", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser, CreatedAt: base},
		{ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent, Status: ActivityStatusCompleted, CreatedAt: base.Add(time.Minute)},
		{ID: "question-1", TaskID: "task-1", Type: ActivityTypeQuestion, Role: RoleAgent, Status: ActivityStatusWaitingUser, CreatedAt: base.Add(2 * time.Minute)},
	} {
		if err := store.Insert(ctx, row); err != nil {
			t.Fatalf("Insert %s: %v", row.ID, err)
		}
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got, want := activityIDs(list), []string{"user-1", "reply-1", "question-1"}; !equalStrings(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// UpdateStatus 进入终态时写入 completed_at；终态一旦落定，后续摘要更新不再改它。
func TestActivityStore_UpdateStatusStampsCompletedAt(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 13, 0, 0, 0, time.UTC)

	if err := store.Insert(ctx, &TaskActivity{
		ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent,
		Status: ActivityStatusRunning, CreatedAt: base,
	}); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if err := store.UpdateStatus(ctx, "reply-1", ActivityStatusCompleted, nil); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	stored, err := store.Get(ctx, "reply-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.CompletedAt.IsZero() {
		t.Fatal("completed_at was not stamped on terminal status")
	}
	stamped := stored.CompletedAt
	if ok, err := store.ReplaceSummaryIfUnchanged(ctx, "reply-1", stored.Summary, "压缩摘要"); err != nil || !ok {
		t.Fatalf("ReplaceSummaryIfUnchanged = %v, %v", ok, err)
	}
	stored, err = store.Get(ctx, "reply-1")
	if err != nil {
		t.Fatalf("Get after summary: %v", err)
	}
	if !stored.CompletedAt.Equal(stamped) {
		t.Fatalf("completed_at changed by summary update: %v -> %v", stamped, stored.CompletedAt)
	}
}

// 旧库升级：completed 回复用 updated_at 回填完成时刻，非终态行保持为空。
func TestMigrationTaskActivitiesBackfillsCompletedAt(t *testing.T) {
	db, err := sql.Open("sqlite", t.TempDir()+"/legacy-completed-at.db")
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE task_activities (
	id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'user_comment',
	author TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT 'empty',
	workflow_version_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (task_id, id)
)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO task_activities (id, task_id, type, role, status, created_at, updated_at) VALUES
		('done', 'task-1', 'agent_reply', 'agent', 'completed', '2026-12-04T10:00:00Z', '2026-12-04T10:05:00Z'),
		('live', 'task-1', 'agent_reply', 'agent', 'running', '2026-12-04T10:01:00Z', '2026-12-04T10:06:00Z')`); err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	if err := migrateTaskActivities(db); err != nil {
		t.Fatalf("migrateTaskActivities: %v", err)
	}
	var done, live string
	if err := db.QueryRow(`SELECT completed_at FROM task_activities WHERE id='done'`).Scan(&done); err != nil {
		t.Fatalf("read done: %v", err)
	}
	if err := db.QueryRow(`SELECT completed_at FROM task_activities WHERE id='live'`).Scan(&live); err != nil {
		t.Fatalf("read live: %v", err)
	}
	if done != "2026-12-04T10:05:00Z" {
		t.Fatalf("completed_at = %q, want updated_at", done)
	}
	if live != "" {
		t.Fatalf("non-terminal completed_at = %q, want empty", live)
	}
}

func activityIDs(rows []*TaskActivity) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.ID)
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
