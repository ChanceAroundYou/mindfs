package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// G-ZM P1.3：set_node_session 把一个已存在且属于同 task/root 的会话绑到一个
// 未成功收尾节点的唯一行上（#78 恢复）。语义（2026-12-15 确认）：
// 只改该行的 SessionKey，不改 MainSessionKey、不自动 resume；
// 不在关联会话集的 session_key 直接拒绝，绝不凭字符串信任落库。

func latestAttemptRow(t *testing.T, store *TaskStore, runID, nodeID string) RunflowNode {
	t.Helper()
	rows, err := store.ListRunflowNodes(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	var latest RunflowNode
	found := false
	for _, row := range rows {
		if row.NodeID != nodeID {
			continue
		}
		if !found || row.ExecutionGen >= latest.ExecutionGen {
			latest, found = row, true
		}
	}
	if !found {
		t.Fatalf("no node run row for %s in %s", nodeID, runID)
	}
	return latest
}

func TestSetNodeSessionBindsExistingSessionToNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-session-bind", "run-session-bind", twoAgentGraph())
	// 活会话先在同 task 的另一节点行上落盘，进入关联集。
	_ = startWorkflowAgentNode(t, store, run.ID, "plan", "sess-live")
	related, err := store.TaskRelatedSessionKeys(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("related: %v", err)
	}
	hasLive := false
	for _, key := range related {
		if key == "sess-live" {
			hasLive = true
		}
	}
	if !hasLive {
		t.Fatalf("related = %v, want sess-live from the sibling row", related)
	}
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-dead")
	if _, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "上游 502"); err != nil {
		t.Fatalf("MarkRunflowNodeRecoveryPending: %v", err)
	}
	if err := svc.SetWorkflowNodeSessionForRouter(ctx, root.ID, run.TaskID, "execute", "sess-live", "绑定活会话恢复"); err != nil {
		t.Fatalf("SetWorkflowNodeSessionForRouter: %v", err)
	}
	latest := latestAttemptRow(t, store, run.ID, "execute")
	if latest.SessionKey != "sess-live" {
		t.Fatalf("latest attempt session = %q, want sess-live", latest.SessionKey)
	}
	if latest.Status != RunflowNodePending {
		t.Fatalf("latest attempt status = %q, want unknown unchanged (no auto resume)", latest.Status)
	}
}

func TestSetNodeSessionRejectsForeignSession(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-session-foreign", "run-session-foreign", twoAgentGraph())
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-dead")
	if _, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "上游 502"); err != nil {
		t.Fatalf("MarkRunflowNodeRecoveryPending: %v", err)
	}
	if err := svc.SetWorkflowNodeSessionForRouter(ctx, root.ID, run.TaskID, "execute", "sess-other-task", "x"); err == nil {
		t.Fatal("binding a session outside the task related set must be refused")
	}
	latest := latestAttemptRow(t, store, run.ID, "execute")
	if latest.SessionKey != "sess-dead" {
		t.Fatalf("row changed despite refusal: session=%q", latest.SessionKey)
	}
}

func TestSetNodeSessionRefusesSuccessfulNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-session-done", "run-session-done", twoAgentGraph())
	_ = startWorkflowAgentNode(t, store, run.ID, "plan", "sess-live")
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-dead")
	if err := store.FinishRunflowNode(ctx, nr, RunflowNodeSuccess, map[string]any{"outcome": "done"}, time.Now().UTC(), "node.succeeded", nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}
	err := svc.SetWorkflowNodeSessionForRouter(ctx, root.ID, run.TaskID, "execute", "sess-live", "x")
	if err == nil {
		t.Fatal("binding onto a successful node must be refused")
	}
	if !strings.Contains(err.Error(), "已完成") && !strings.Contains(err.Error(), "收尾") && !strings.Contains(err.Error(), "成功") {
		t.Fatalf("err = %v, want a finished-node refusal", err)
	}
	latest := latestAttemptRow(t, store, run.ID, "execute")
	if latest.SessionKey != "sess-dead" {
		t.Fatalf("successful row session changed: %q", latest.SessionKey)
	}
}

func TestNodeSessionRebindRejectsStaleBinding(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-cas", "run-cas", twoAgentGraph())
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "original")
	if ok, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "timeout"); err != nil || !ok {
		t.Fatalf("unknown %v %v", ok, err)
	}
	nr = latestAttemptRow(t, store, run.ID, "execute")
	if err := store.RebindWorkflowNodeSession(ctx, nr, "current"); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.WorkflowNodeHasSession(ctx, run.ID, nr.NodeID, "original"); err != nil || !ok {
		t.Fatalf("original session absent from history: %v", err)
	}
	if err := store.RebindWorkflowNodeSession(ctx, nr, "stale"); err == nil {
		t.Fatal("stale binding replaced current session")
	}
	if latestAttemptRow(t, store, run.ID, "execute").SessionKey != "current" {
		t.Fatal("current session changed")
	}
	current := latestAttemptRow(t, store, run.ID, "execute")
	if err := store.RebindWorkflowNodeSession(ctx, current, "original"); err != nil {
		t.Fatal(err)
	}
	if err := store.RebindWorkflowNodeSession(ctx, nr, "stale"); err == nil {
		t.Fatal("stale snapshot accepted after A-B-A rebind")
	}
	if _, won, err := store.CreateRetryRunflowNodeWithSession(ctx, run, nr, nr.SessionKey); err == nil || won {
		t.Fatal("stale binding created a retry")
	}
	fresh := latestAttemptRow(t, store, run.ID, "execute")
	next, won, err := store.CreateRetryRunflowNodeWithSession(ctx, run, fresh, fresh.SessionKey)
	if err != nil || !won || next.BindingVersion != nr.BindingVersion+2 {
		t.Fatalf("retry version=%d won=%v err=%v", next.BindingVersion, won, err)
	}

}

func TestFinishNodeRejectsStaleSession(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-late", "run-late", twoAgentGraph())
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "current")
	stale := nr
	stale.SessionKey = "previous"
	if err := store.FinishRunflowNode(ctx, stale, RunflowNodeSuccess, nil, time.Now(), "test", nil); err == nil {
		t.Fatal("old session settled active attempt")
	}
	if err := store.FinishRunflowNode(ctx, nr, RunflowNodeSuccess, nil, time.Now(), "test", nil); err != nil {
		t.Fatal(err)
	}
}

func TestDetachedNodeIgnoresInitialSession(t *testing.T) {
	binding := SessionBinding{Mode: SessionBindingSessionID, SessionID: "initial"}
	n := RunflowNode{BindingVersion: 2}
	if got := effectiveWorkflowBoundSessionKey(binding, n); got != "" {
		t.Errorf("revived %q", got)
	}
	if _, _, err := effectiveWorkflowSessionStrategy(WorkflowNode{}, SessionBinding{Mode: SessionBindingRunflowMain}, n); err == nil {
		t.Error("detached node silently re-applied initial session policy")
	}
	explicit := RunflowNode{Input: map[string]any{workflowNodeSessionModeKey: RouterSessionModeNew}}
	if got := effectiveWorkflowBoundSessionKey(binding, explicit); got != "" {
		t.Errorf("revived %q", got)
	}
	if got, _, err := effectiveWorkflowSessionStrategy(WorkflowNode{}, SessionBinding{Mode: SessionBindingRunflowMain}, explicit); err != nil || got != SessionStrategyNew {
		t.Errorf("explicit new session strategy = %q (%v)", got, err)
	}
}
