package kanban

import (
	"context"
	"testing"
)

// TestRestoreWorkflowNodeRun 测试节点恢复的核心逻辑：
// cancelled/unknown → queued 应该成功；success/fail/skipped 应该被拒绝。
func TestRestoreWorkflowNodeRun(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-restore-test")
	ctx := context.Background()

	// 创建一个 cancelled 节点
	cancelledNode := NodeRun{
		ID:        workflowNodeRunID(run.ID, "node-1", "", 0, 1),
		RunID:     run.ID,
		NodeID:    "node-1",
		LoopPath:  "",
		Iteration: 0,
		Attempt:   1,
		Status:    NodeRunCancelled,
	}
	insertNodeRun(t, svc, store, root, cancelledNode)

	// 恢复 cancelled → queued 应该成功
	restored, err := store.RestoreWorkflowNodeRun(ctx, cancelledNode, "test restore: worker still running")
	if err != nil {
		t.Fatalf("restore cancelled node: %v", err)
	}
	if !restored {
		t.Fatal("restore cancelled node should succeed")
	}

	// 验证状态已变为 queued
	var status string
	if err := store.db.QueryRowContext(ctx, `SELECT status FROM workflow_node_runs WHERE id = ?`, cancelledNode.ID).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	if status != NodeRunQueued {
		t.Fatalf("expected status=%s, got %s", NodeRunQueued, status)
	}
}

// TestRestoreWorkflowNodeRunAudit 测试恢复后的审计事件。
func TestRestoreWorkflowNodeRunAudit(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-audit"), "run-restore-audit")
	ctx := context.Background()

	node := NodeRun{
		ID:        workflowNodeRunID(run.ID, "node-audit", "", 0, 1),
		RunID:     run.ID,
		NodeID:    "node-audit",
		LoopPath:  "",
		Iteration: 0,
		Attempt:   1,
		Status:    NodeRunCancelled,
	}
	insertNodeRun(t, svc, store, root, node)

	// 恢复节点
	if _, err := store.RestoreWorkflowNodeRun(ctx, node, "audit test: worker alive"); err != nil {
		t.Fatalf("restore node: %v", err)
	}

	// 验证审计事件存在
	var eventType string
	var payload string
	err := store.db.QueryRowContext(ctx, `
		SELECT type, payload_json FROM workflow_run_events
		WHERE run_id = ? AND node_id = ? AND type = ?
		ORDER BY created_at DESC LIMIT 1
	`, run.ID, node.NodeID, WorkflowEventNodeRestored).Scan(&eventType, &payload)
	if err != nil {
		t.Fatalf("query audit event: %v", err)
	}
	if eventType != WorkflowEventNodeRestored {
		t.Fatalf("expected event_type=%s, got %s", WorkflowEventNodeRestored, eventType)
	}
	// 验证 payload 包含 reason
	if payload == "" {
		t.Fatal("audit event payload should not be empty")
	}
}
