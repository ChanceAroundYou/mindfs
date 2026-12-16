package kanban

import (
	"context"
	"testing"
	"time"
)

// TestRecheckAutoRestoreActiveWorker 测试巡检自动恢复：worker 会话仍活时，
// unknown/cancelled 节点被自动恢复到 queued。
func TestRecheckAutoRestoreActiveWorker(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-recheck-restore")
	ctx := context.Background()

	// 插入一个 cancelled 节点，会话键指向一个活跃的会话
	cancelledNode := NodeRun{
		ID:         workflowNodeRunID(run.ID, "node-1", "", 0, 1),
		RunID:      run.ID,
		NodeID:     "node-1",
		LoopPath:   "",
		Iteration:  0,
		Attempt:    1,
		Status:     NodeRunCancelled,
		SessionKey: "active-session",
	}
	insertNodeRun(t, svc, store, root, cancelledNode)

	// 模拟活跃会话：sessionLiveProbe 返回 Active=true，最近有输出
	now := time.Now().UTC()
	recent := now.Add(-1 * time.Minute) // 1 分钟前有活动
	svc.sessionLiveProbe = func(sessionKey string) (SessionLiveState, bool) {
		if sessionKey == "active-session" {
			return SessionLiveState{
				Active:      true,
				EventSeq:    123,
				LastEventAt: recent,
			}, true
		}
		return SessionLiveState{}, false
	}

	// 跑一拍巡检
	err := svc.recheckRecoveredWorkflowRuns(ctx, root.ID, now)
	if err != nil {
		t.Fatalf("recheckRecoveredWorkflowRuns failed: %v", err)
	}

	// 验证节点被恢复到 queued
	fresh, err := store.WorkflowNodeRunByID(ctx, cancelledNode.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID failed: %v", err)
	}
	if fresh.Status != NodeRunQueued {
		t.Fatalf("expected status=queued, got %s", fresh.Status)
	}

	// 验证有恢复事件
	events, err := store.ListWorkflowRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowRunEvents failed: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == WorkflowEventNodeRestored {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected node_restored event")
	}
}

// TestRecheckNoRestoreInactiveWorker 测试巡检不恢复：worker 会话不活时，
// unknown/cancelled 节点保持原状。
func TestRecheckNoRestoreInactiveWorker(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-recheck-no-restore")
	ctx := context.Background()

	// 插入一个 unknown 节点，会话键指向一个不活跃的会话
	unknownNode := NodeRun{
		ID:         workflowNodeRunID(run.ID, "node-1", "", 0, 1),
		RunID:      run.ID,
		NodeID:     "node-1",
		LoopPath:   "",
		Iteration:  0,
		Attempt:    1,
		Status:     NodeRunUnknown,
		SessionKey: "inactive-session",
	}
	insertNodeRun(t, svc, store, root, unknownNode)

	// 模拟不活跃会话
	svc.sessionLiveProbe = func(sessionKey string) (SessionLiveState, bool) {
		if sessionKey == "inactive-session" {
			return SessionLiveState{
				Active:      false,
				EventSeq:    100,
				LastEventAt: time.Time{},
			}, true
		}
		return SessionLiveState{}, false
	}

	// 跑一拍巡检
	now := time.Now().UTC()
	err := svc.recheckRecoveredWorkflowRuns(ctx, root.ID, now)
	if err != nil {
		t.Fatalf("recheckRecoveredWorkflowRuns failed: %v", err)
	}

	// 验证节点状态没变（仍是 unknown）
	fresh, err := store.WorkflowNodeRunByID(ctx, unknownNode.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID failed: %v", err)
	}
	if fresh.Status != NodeRunUnknown {
		t.Fatalf("expected status=unknown (not restored), got %s", fresh.Status)
	}
}

// TestRecheckNoRestoreStaleWorker 测试巡检不恢复：worker 会话有活动但太久以前，
// unknown/cancelled 节点保持原状。
func TestRecheckNoRestoreStaleWorker(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-recheck-stale")
	ctx := context.Background()

	// 插入一个 cancelled 节点
	cancelledNode := NodeRun{
		ID:         workflowNodeRunID(run.ID, "node-1", "", 0, 1),
		RunID:      run.ID,
		NodeID:     "node-1",
		LoopPath:   "",
		Iteration:  0,
		Attempt:    1,
		Status:     NodeRunCancelled,
		SessionKey: "stale-session",
	}
	insertNodeRun(t, svc, store, root, cancelledNode)

	// 模拟会话活跃但最后活动是 10 分钟前（超过 5 分钟窗口）
	now := time.Now().UTC()
	stale := now.Add(-10 * time.Minute)
	svc.sessionLiveProbe = func(sessionKey string) (SessionLiveState, bool) {
		if sessionKey == "stale-session" {
			return SessionLiveState{
				Active:      true,
				EventSeq:    200,
				LastEventAt: stale,
			}, true
		}
		return SessionLiveState{}, false
	}

	// 跑一拍巡检
	err := svc.recheckRecoveredWorkflowRuns(ctx, root.ID, now)
	if err != nil {
		t.Fatalf("recheckRecoveredWorkflowRuns failed: %v", err)
	}

	// 验证节点状态没变（仍是 cancelled）
	fresh, err := store.WorkflowNodeRunByID(ctx, cancelledNode.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID failed: %v", err)
	}
	if fresh.Status != NodeRunCancelled {
		t.Fatalf("expected status=cancelled (not restored), got %s", fresh.Status)
	}
}