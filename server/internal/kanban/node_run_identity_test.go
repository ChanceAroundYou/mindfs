package kanban

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

func TestResolveRunflowNodePrefersCanonicalWorkflowIdentity(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("resolve-wf-root", "resolve-wf-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "resolve-wf-task", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "resolve-wf-event", TaskID: "resolve-wf-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &Runflow{ID: "resolve-wf-run", TaskID: "resolve-wf-task", Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflow: %v", err)
	}
	if _, _, err := store.ClaimRunflowNode(ctx, RunflowNode{ID: "nr-wf", RunID: run.ID, NodeID: "n", Status: RunflowNodePending}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := store.UpsertRunflowNode(ctx, RunflowNode{ID: "nr-wf", RunID: run.ID, NodeID: "n", Status: RunflowNodeRunning, SessionKey: "sess-wf"}); err != nil {
		t.Fatalf("mark running: %v", err)
	}

	rec, source, err := ResolveRunflowNode(ctx, store, "nr-wf")
	if err != nil {
		t.Fatalf("ResolveRunflowNode: %v", err)
	}
	if source != RunflowNodeSourceWorkflow {
		t.Fatalf("source = %q, want %q", source, RunflowNodeSourceWorkflow)
	}
	if rec.ID != "nr-wf" || rec.TaskID != "resolve-wf-task" || rec.RootID != root.ID || rec.SessionKey != "sess-wf" || rec.Status != RunflowNodeRunning {
		t.Fatalf("resolved record = %#v", rec)
	}
	legacy, err := GetRunflowNode(ctx, store, "nr-wf")
	if err != nil {
		t.Fatalf("GetRunflowNode: %v", err)
	}
	if legacy != rec {
		t.Fatalf("GetRunflowNode = %#v, want canonical %#v", legacy, rec)
	}
}

// WP-03 的 node_runs 影子行没有 run/node 归属，但旧留言与启动恢复仍按 id 读它；
// 新运行时建表后必须继续可读，不能被 canonical 解析吞掉。
func TestResolveRunflowNodeKeepsLegacyOutboxRowsReadable(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("resolve-legacy-root", "resolve-legacy-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "resolve-legacy-task", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "resolve-legacy-event", TaskID: "resolve-legacy-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// 升级前的存量：只有 node_runs 影子行 + 一条留言，没有任何 workflow run。
	seedLegacyNodeRun(t, store, "nr-legacy", "resolve-legacy-task", root.ID, "sess-legacy")
	if _, err := recordCommentForTest(ctx, t, store, commentFixture{
		TaskID: "resolve-legacy-task", CommentID: "c-legacy", RootID: root.ID,
		Message: "旧留言", Author: "user",
	}); err != nil {
		t.Fatalf("RecordComment: %v", err)
	}

	rec, source, err := ResolveRunflowNode(ctx, store, "nr-legacy")
	if err != nil {
		t.Fatalf("ResolveRunflowNode: %v", err)
	}
	if source != RunflowNodeSourceLegacy {
		t.Fatalf("source = %q, want %q", source, RunflowNodeSourceLegacy)
	}
	if rec.ID != "nr-legacy" || rec.TaskID != "resolve-legacy-task" || rec.RootID != root.ID || rec.SessionKey != "sess-legacy" || rec.Status != NodeRunStatusActive {
		t.Fatalf("legacy record = %#v", rec)
	}
	got, err := getCommentForTest(ctx, store, "c-legacy")
	if err != nil || got.Message != "旧留言" {
		t.Fatalf("legacy comment no longer readable: %#v err=%v", got, err)
	}
	items, err := store.ListContinueRequests(ctx, "resolve-legacy-task")
	if err != nil || len(items) != 1 || items[0].CommentID != "c-legacy" {
		t.Fatalf("ListContinueRequests = %#v err=%v", items, err)
	}
}

// 同一 id 同时出现在两张表时，canonical 必须胜出：新运行时不能把执行身份
// 解析回没有 run/node 归属的旧影子行。
func TestResolveRunflowNodePrefersWorkflowWhenLegacyIDCollides(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("resolve-collide-root", "resolve-collide-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "resolve-collide-task", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "resolve-collide-event", TaskID: "resolve-collide-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := recordCommentForTest(ctx, t, store, commentFixture{
		TaskID: "resolve-collide-task", CommentID: "c-collide", RootID: root.ID,
		Message: "旧留言", Author: "user",
	}); err != nil {
		t.Fatalf("RecordComment: %v", err)
	}
	seedLegacyNodeRun(t, store, "nr-collide", "resolve-collide-task", root.ID, "sess-legacy")
	run := &Runflow{ID: "resolve-collide-run", TaskID: "resolve-collide-task", Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflow: %v", err)
	}
	if _, _, err := store.ClaimRunflowNode(ctx, RunflowNode{ID: "nr-collide", RunID: run.ID, NodeID: "n", Status: RunflowNodePending}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := store.UpsertRunflowNode(ctx, RunflowNode{ID: "nr-collide", RunID: run.ID, NodeID: "n", Status: RunflowNodeRunning, SessionKey: "sess-wf"}); err != nil {
		t.Fatalf("mark running: %v", err)
	}

	rec, source, err := ResolveRunflowNode(ctx, store, "nr-collide")
	if err != nil {
		t.Fatalf("ResolveRunflowNode: %v", err)
	}
	if source != RunflowNodeSourceWorkflow || rec.SessionKey != "sess-wf" || rec.Status != RunflowNodeRunning {
		t.Fatalf("resolved = %#v source=%q, want canonical running row", rec, source)
	}
}

// seedLegacyNodeRun 造一条升级前的 node_runs 影子行——G-WTQ 之后这是
// ResolveRunflowNode 判 legacy 来源的唯一入口。
func seedLegacyNodeRun(t *testing.T, store *TaskStore, id, taskID, rootID, sessionKey string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(context.Background(), `
INSERT INTO node_runs (id, task_id, root_id, session_key, status, attempt, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, 1, ?, ?)`, id, taskID, rootID, sessionKey, NodeRunStatusActive, now, now); err != nil {
		t.Fatalf("seed node run %s: %v", id, err)
	}
}
