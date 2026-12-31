package kanban

import (
	"context"
	"testing"
	"time"
)

// 活跃可能来自同会话的别轮，不能撤销取消决定。
func TestRecheckPreservesCancelledActiveWorker(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-recheck-restore")
	ctx := context.Background()

	// 插入一个 cancelled 节点，会话键指向一个活跃的会话
	cancelledNode := RunflowNode{
		ID:         runflowNodeID(run.ID, "node-1", "", 0),
		RunID:      run.ID,
		NodeID:     "node-1",
		LoopPath:   "",
		Iteration:  0,
		Status:     RunflowNodeCancelled,
		SessionKey: "active-session",
	}
	insertRunflowNode(t, svc, store, root, cancelledNode)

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
	err := svc.recheckRecoveredRunflows(ctx, root.ID, now)
	if err != nil {
		t.Fatalf("recheckRecoveredRunflows failed: %v", err)
	}

	// 验证节点仍为 cancelled
	fresh, err := store.RunflowNodeByID(ctx, cancelledNode.ID)
	if err != nil {
		t.Fatalf("RunflowNodeByID failed: %v", err)
	}
	if fresh.Status != RunflowNodeCancelled {
		t.Fatalf("expected status=cancelled, got %s", fresh.Status)
	}

	// 验证没有恢复事件
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents failed: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == WorkflowEventNodeRestored {
			found = true
			break
		}
	}
	if found {
		t.Fatal("unexpected node_restored event")
	}
}

// TestRecheckNoRestoreInactiveWorker 测试巡检不恢复：worker 会话不活时，
// unknown/cancelled 节点保持原状。
func TestRecheckNoRestoreInactiveWorker(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-recheck-no-restore")
	ctx := context.Background()

	// 插入一个 unknown 节点，会话键指向一个不活跃的会话
	unknownNode := RunflowNode{
		ID:         runflowNodeID(run.ID, "node-1", "", 0),
		RunID:      run.ID,
		NodeID:     "node-1",
		LoopPath:   "",
		Iteration:  0,
		Status:     RunflowNodePending,
		SessionKey: "inactive-session",
	}
	insertRunflowNode(t, svc, store, root, unknownNode)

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
	err := svc.recheckRecoveredRunflows(ctx, root.ID, now)
	if err != nil {
		t.Fatalf("recheckRecoveredRunflows failed: %v", err)
	}

	// 验证节点状态没变（仍是 unknown）
	fresh, err := store.RunflowNodeByID(ctx, unknownNode.ID)
	if err != nil {
		t.Fatalf("RunflowNodeByID failed: %v", err)
	}
	if fresh.Status != RunflowNodePending {
		t.Fatalf("expected status=unknown (not restored), got %s", fresh.Status)
	}
}

// TestRecheckNoRestoreStaleWorker 测试巡检不恢复：worker 会话有活动但太久以前，
// unknown/cancelled 节点保持原状。
func TestRecheckNoRestoreStaleWorker(t *testing.T) {
	svc, root, store, _, run := newRuntimeHarness(t, agentGraph("node-1"), "run-recheck-stale")
	ctx := context.Background()

	// 插入一个 cancelled 节点
	cancelledNode := RunflowNode{
		ID:         runflowNodeID(run.ID, "node-1", "", 0),
		RunID:      run.ID,
		NodeID:     "node-1",
		LoopPath:   "",
		Iteration:  0,
		Status:     RunflowNodeCancelled,
		SessionKey: "stale-session",
	}
	insertRunflowNode(t, svc, store, root, cancelledNode)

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
	err := svc.recheckRecoveredRunflows(ctx, root.ID, now)
	if err != nil {
		t.Fatalf("recheckRecoveredRunflows failed: %v", err)
	}

	// 验证节点状态没变（仍是 cancelled）
	fresh, err := store.RunflowNodeByID(ctx, cancelledNode.ID)
	if err != nil {
		t.Fatalf("RunflowNodeByID failed: %v", err)
	}
	if fresh.Status != RunflowNodeCancelled {
		t.Fatalf("expected status=cancelled (not restored), got %s", fresh.Status)
	}
}
