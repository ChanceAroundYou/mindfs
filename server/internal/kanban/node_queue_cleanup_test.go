package kanban

import (
	"context"
	"testing"
)

func enqueueNodeMessageForTest(t *testing.T, store *TaskStore, rootID, taskID, runID, nodeID, sessionKey string, version int64, body string) QueuedMessage {
	t.Helper()
	msg := mqNodeMessage(taskID, nodeID, body)
	msg.RootID = rootID
	msg.RunflowID = runID
	msg.TargetSessionKey = sessionKey
	msg.BindingVersion = version
	return mustEnqueueMQ(t, NewMessageQueueStore(store.db), msg)
}

func pendingNodeMessagesForTest(t *testing.T, store *TaskStore, rootID, taskID, runID, nodeID, sessionKey string, version int64) []QueuedMessage {
	t.Helper()
	msgs, err := NewMessageQueueStore(store.db).ListPendingForTarget(context.Background(), MessageTarget{
		TaskID: taskID, Kind: MessageTargetNode, RunflowID: runID, NodeID: nodeID,
		SessionKey: sessionKey, BindingVersion: version,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget: %v", err)
	}
	return msgs
}

func TestExplicitNodeUnbindClearsQueuedMessages(t *testing.T) {
	ctx := context.Background()
	store, _, run, root := newWorkflowCommentFixture(t, "task-unbind", "run-unbind", workflowCommentTestGraph)
	nr := startWorkflowAgentNode(t, store, run.ID, "build", "session-old")
	enqueueNodeMessageForTest(t, store, root.ID, "task-unbind", run.ID, "build", "session-old", nr.BindingVersion, "过期留言")

	if err := store.RebindWorkflowNodeSessionForRouter(ctx, nr, "", "user-unbind", true); err != nil {
		t.Fatalf("RebindWorkflowNodeSessionForRouter: %v", err)
	}
	msgs := pendingNodeMessagesForTest(t, store, root.ID, "task-unbind", run.ID, "build", "session-old", nr.BindingVersion)
	if len(msgs) != 0 {
		t.Fatalf("unbind retained queued messages: %+v", msgs)
	}
}

func TestExplicitNodeSessionSwitchClearsStaleQueuedMessages(t *testing.T) {
	ctx := context.Background()
	store, _, run, root := newWorkflowCommentFixture(t, "task-switch", "run-switch", workflowCommentTestGraph)
	nr := startWorkflowAgentNode(t, store, run.ID, "build", "session-old")
	enqueueNodeMessageForTest(t, store, root.ID, "task-switch", run.ID, "build", "session-old", nr.BindingVersion, "旧会话留言")

	if err := store.RebindWorkflowNodeSessionForRouter(ctx, nr, "session-new", "user-switch", true); err != nil {
		t.Fatalf("RebindWorkflowNodeSessionForRouter: %v", err)
	}
	msgs := pendingNodeMessagesForTest(t, store, root.ID, "task-switch", run.ID, "build", "session-old", nr.BindingVersion)
	if len(msgs) != 0 {
		t.Fatalf("switch retained stale queued messages: %+v", msgs)
	}
}

func TestRemoveFutureNodeClearsQueuedMessages(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-remove", "run-remove", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "session-build")
	enqueueNodeMessageForTest(t, store, root.ID, "task-remove", run.ID, "review", "", 0, "要删节点的留言")
	current, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{{
		ID: "remove-review", Op: "remove_future_node", NodeID: "review",
	}}}
	if err := svc.PatchRunflowForRouter(ctx, root.ID, "task-remove", run.ID, current.Revision, patch, "删掉未触发节点"); err != nil {
		t.Fatalf("PatchRunflowForRouter: %v", err)
	}
	msgs := pendingNodeMessagesForTest(t, store, root.ID, "task-remove", run.ID, "review", "", 0)
	if len(msgs) != 0 {
		t.Fatalf("removed node retained queued messages: %+v", msgs)
	}
}
