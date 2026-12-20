package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

// W2：会话回合结算事件的生产端必须挂在 EndSessionTurn 上。
//
// 这是整条链的唯一接缝：EndSessionTurn 是回合的终结器（成功 / 出错 / 取消都经过
// 它）。少了这一处，Router 永远不知道用户在任务详情里推进过会话 —— 线上 #68 的
// 进度就是这样整段丢失的。
func TestEndSessionTurnEmitsTurnSettledEvent(t *testing.T) {
	ctx := context.Background()
	app, rootID, sessionKey := newTaskQuestionTestApp(t, "task-turn-settled")
	if err := app.Kanban.SetTaskMainSessionKey(ctx, rootID, "task-turn-settled", sessionKey); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	turnID := app.SetSessionPendingReply(rootID, sessionKey, "提问会话", "turn-settled-1")
	if turnID == "" {
		t.Fatal("SetSessionPendingReply returned an empty turn id")
	}
	app.EndSessionTurn(rootID, sessionKey, "", turnID)

	svc, err := app.GetKanbanService()
	if err != nil {
		t.Fatalf("GetKanbanService: %v", err)
	}
	events, err := svc.ListRouterEventsForTask(ctx, rootID, "task-turn-settled")
	if err != nil {
		t.Fatalf("ListRouterEventsForTask: %v", err)
	}
	var settled []kanban.RouterEvent
	for _, ev := range events {
		if ev.Kind == kanban.RouterEventTurnSettled {
			settled = append(settled, ev)
		}
	}
	if len(settled) != 1 {
		t.Fatalf("turn_settled events = %d, want 1", len(settled))
	}
	if !strings.Contains(settled[0].PayloadJSON, "session_key") {
		t.Fatalf("event payload lost the session: %s", settled[0].PayloadJSON)
	}
}

// 非任务会话不该产生任务事件：普通聊天会话每轮都落一条也只是噪音。
func TestEndSessionTurnIgnoresNonTaskSession(t *testing.T) {
	ctx := context.Background()
	app, rootID, _ := newTaskQuestionTestApp(t, "task-turn-other")
	other := app.SetSessionPendingReply(rootID, "sess-plain-chat", "普通会话", "turn-plain-1")
	app.EndSessionTurn(rootID, "sess-plain-chat", "", other)

	svc, err := app.GetKanbanService()
	if err != nil {
		t.Fatalf("GetKanbanService: %v", err)
	}
	events, err := svc.ListRouterEventsForTask(ctx, rootID, "task-turn-other")
	if err != nil {
		t.Fatalf("ListRouterEventsForTask: %v", err)
	}
	for _, ev := range events {
		if ev.Kind == kanban.RouterEventTurnSettled {
			t.Fatalf("non-task session produced %s", ev.PayloadJSON)
		}
	}
}

func TestEndSessionTurnReopenedWorker(t *testing.T) {
	const taskID = "task-reopen-turn"
	ctx := context.Background()
	app, rootID, key := newTaskQuestionTestApp(t, taskID)
	root, err := app.GetRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	store, err := kanban.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	run := &kanban.WorkflowRun{ID: "run-reopen", TaskID: taskID, Revision: 1, Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "fix", Kind: kanban.NodeKindAgent}, {ID: "verify", Kind: kanban.NodeKindAgent}}}}
	if err := store.CreateWorkflowRunAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	run, err = store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	node, ok, err := store.ClaimWorkflowNodeRun(ctx, kanban.NodeRun{ID: "nr-fix", NodeID: "fix", RunID: run.ID, Attempt: 1, Status: kanban.NodeRunQueued, SessionKey: key})
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := store.BeginWorkflowNodeRun(ctx, node, time.Now()); err != nil {
		t.Fatal(err)
	}
	first := app.SetSessionPendingReply(rootID, key, "fix", "first")
	app.endSessionTurn(rootID, key, "", first, &node)
	if err := store.FinishWorkflowNodeRun(ctx, node, kanban.NodeRunSuccess, nil, time.Now(), kanban.WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	done, err := store.WorkflowNodeRunByID(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, ok, err := store.CreateRetryWorkflowNodeRunWithSession(ctx, run, done, key)
	if err != nil || !ok || next.ID != node.ID || next.ExecutionGen != 1 || next.SessionKey != key {
		t.Fatalf("reopen: %v %v", ok, err)
	}
	if err := store.BeginWorkflowNodeRun(ctx, next, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.ClaimWorkflowNodeRun(ctx, kanban.NodeRun{ID: "nr-verify", NodeID: "verify", RunID: run.ID, Attempt: 1, Status: kanban.NodeRunQueued, SessionKey: key}); err != nil || !ok {
		t.Fatalf("sibling: %v %v", ok, err)
	}
	second := app.SetSessionPendingReply(rootID, key, "fix", "second")
	if first == "" || second == "" || first == second {
		t.Fatal("missing distinct turn IDs")
	}
	app.endSessionTurn(rootID, key, "", first, &node)
	app.endSessionTurn(rootID, key, "", second, &next)
	app.endSessionTurn(rootID, key, "", second, &next)
	stale := app.SetSessionPendingReply(rootID, key, "fix", "stale")
	app.endSessionTurn(rootID, key, "", stale, &node)
	events, err := app.Kanban.ListRouterEventsForTask(ctx, rootID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, ev := range events {
		if ev.Kind != kanban.RouterEventTurnSettled {
			continue
		}
		if ev.RunID != run.ID || ev.TaskID != taskID || ev.NodeID != node.NodeID || seen[ev.StepID] != "" {
			t.Fatalf("wrong owner or duplicate: %s/%s/%s", ev.RunID, ev.NodeID, ev.StepID)
		}
		seen[ev.StepID] = ev.TurnID
	}
	if len(seen) != 2 || seen[first] == "" || seen[second] == "" || seen[first] == seen[second] {
		t.Fatalf("turns: %v", seen)
	}
}
