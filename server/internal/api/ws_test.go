package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"

	"github.com/gorilla/websocket"
)

// Task 7 (Phase 2): WebSocket activity broadcasting.
//
// The plan's sketch attaches a StreamHub straight onto ActivityService; in this
// repository the hub lives in the per-account api.AppContext and ActivityService
// only knows the mindfs.ActivityBroadcaster port (Task 5). These tests wire the
// real adapter and read the events over a real WebSocket so that
// adapt → BroadcastAll → SendToClient → WriteJSON is all covered.

// fakeActivityWorkflowExecutor only wakes the run: the router reply must stay
// running until the runtime settles it (see Service.settleWorkflowReply).
type fakeActivityWorkflowExecutor struct{}

func (fakeActivityWorkflowExecutor) ExecuteActivityWorkflow(context.Context, mindfs.Task, *mindfs.Runflow) error {
	return nil
}

// fakeWorkflowRecommenderLLM always recommends the specified workflow ID.
type fakeWorkflowRecommenderLLM struct {
	workflowID string
}

func (f fakeWorkflowRecommenderLLM) Call(ctx context.Context, prompt string) (string, error) {
	return `{"workflow_id":"` + f.workflowID + `","reason":"test"}`, nil
}

// newActivityWSFixture builds the real per-root mindfs wiring (same shape as
// activitiesHandler) plus an AppContext whose hub is the broadcast target.
func newActivityWSFixture(t *testing.T, hold ...bool) (*AppContext, *mindfs.Service, string, string) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
	svc := mindfs.NewService(singleRootProviderT{root: root})
	svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeRoute})
	svc.SetRouterAgent(wsWorkflowRouter{})
	svc.SetWriterGate(mindfs.NewWriterGate())
	svc.Workflows = mindfs.NewWorkflowStoreAt(t.TempDir())

	graph := mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{
		{ID: "step-1", Name: "分析", Kind: mindfs.NodeKindNotify},
		{ID: "step-2", Name: "收尾", Kind: mindfs.NodeKindNotify},
	}}
	if len(hold) > 0 && hold[0] {
		graph.Edges = []mindfs.WorkflowEdge{{From: "step-1", To: "step-2"}}
		release := make(chan struct{})
		svc.SetWorkflowNodeRunner(wsHeldRunner{release})
		t.Cleanup(func() { close(release) })
		graph.Nodes[0].Kind = mindfs.NodeKindAgent
		graph.Nodes[0].Params = map[string]any{"prompt": "等待运行结束", "agent": "claude"}
	}
	if _, err := svc.Workflows.CreateDraft(ctx, "workflow-1", "", "tester", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := svc.Workflows.PublishDraft(ctx, "workflow-1", "r1", "tester"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	// Add metadata so the recommender considers workflow-1 as a candidate.
	if err := svc.Workflows.UpdateMeta(ctx, "workflow-1", &mindfs.WorkflowMeta{
		Name:              "Test workflow",
		Description:       "Simple two-step test workflow",
		AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}

	// Inject a fake LLM that always recommends workflow-1, so the recommender
	// returns it instead of ErrNoRecommendation.
	svc.SetWorkflowLLM(fakeWorkflowRecommenderLLM{workflowID: "workflow-1"})

	detail, err := svc.CreateTask(ctx, mindfs.CreateTaskInput{
		RootID: root.ID, Input: "", // empty to avoid triggering background activity goroutine
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// 活动创建会异步启动回合；回合再唤醒 workflow driver。两条都是后台
	// goroutine，测试断言完就拆 TempDir 会撞上「driver 还在写库」。先等回合退出
	// （此时 driver 一定已注册），再等 driver 空闲。
	t.Cleanup(func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.WaitActivityTurnsIdle(waitCtx)
		_ = svc.WaitRunflowIdle(waitCtx, root.ID, detail.Task.ID)
	})

	app := &AppContext{Kanban: svc}
	svc.SetActivityBroadcaster(NewTaskActivityBroadcaster(app))
	svc.SetTaskMessageBroadcaster(NewTaskMessageBroadcaster(app))
	return app, svc, root.ID, detail.Task.ID
}

// readActivityBroadcast reads until one event of wantType satisfies match.
// Unlike readBroadcast it can skip earlier events of the same type (a run's
// link/status updates all use task.activity.updated).
func readActivityBroadcast(t *testing.T, conn *websocket.Conn, wantType string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read broadcast (want %s): %v", wantType, err)
		}
		if resp.Type != wantType {
			continue
		}
		if match == nil || match(resp.Payload) {
			return resp.Payload
		}
	}
}

// 任务消息的 WS 事件（真值 message_queue）：入队广播 task.message.queued。
// 前端不再依赖 task.activity.created 承载对话流。
func TestWebSocket_TaskMessageEvents(t *testing.T) {
	app, _, rootID, taskID := newActivityWSFixture(t)
	conn := dialHub(t, app.GetSessionStreamHub())
	h := (&HTTPHandler{AppContext: app}).Routes()

	body := `{"root_id":"` + rootID + `","body":"test","workflow_choice":"empty"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	payload := readActivityBroadcast(t, conn, EventTaskMessageQueued, func(p map[string]any) bool {
		return p["task_id"] == taskID
	})
	if payload["task_id"] != taskID {
		t.Fatalf("payload task_id = %v, want %q", payload["task_id"], taskID)
	}
	message, ok := payload["message"].(map[string]any)
	if !ok || message == nil {
		t.Fatalf("payload.message missing: %#v", payload)
	}
	if message["body"] != "test" || message["id"] == "" || message["state"] == "" || message["target_kind"] == "" {
		t.Fatalf("message payload incomplete: %#v", message)
	}
}

// 取消广播：Router 关闭时留言留在队列不消费，取消时序才确定。
func TestWebSocket_TaskMessageCancelledEvent(t *testing.T) {
	app, svc, rootID, taskID := newActivityWSFixture(t)
	svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeOff})
	conn := dialHub(t, app.GetSessionStreamHub())
	h := (&HTTPHandler{AppContext: app}).Routes()

	body := `{"root_id":"` + rootID + `","body":"test","workflow_choice":"empty"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	messageID, _ := decodeBody(t, rec)["message"].(map[string]any)["id"].(string)
	if messageID == "" {
		t.Fatal("message id missing")
	}

	cancelRec := doReq(t, h, http.MethodDelete, "/api/tasks/"+taskID+"/messages/"+messageID+"?root_id="+rootID, "")
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", cancelRec.Code, cancelRec.Body.String())
	}
	cancelPayload := readActivityBroadcast(t, conn, EventTaskMessageCancelled, func(p map[string]any) bool {
		return p["task_id"] == taskID
	})
	cancelled, _ := cancelPayload["message"].(map[string]any)
	if id, _ := cancelled["id"].(string); id != messageID {
		t.Fatalf("cancel payload message = %v, want %s", cancelled, messageID)
	}
}

// Run 结算把占位回复写成终态的广播仍由 mindfs 侧遗留路径产生；HTTP 活动
// 入口已退役，前置状态改经服务直接驱动。
func TestWebSocket_ActivityUpdatedEvent(t *testing.T) {
	app, svc, rootID, taskID := newActivityWSFixture(t)
	conn := dialHub(t, app.GetSessionStreamHub())

	activitySvc, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	_, agentAct, err := activitySvc.CreateUserActivity(context.Background(), taskID, "test", mindfs.CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	activityID := agentAct.ID
	runID := awaitRouterRun(t, svc, rootID, taskID, activityID)
	if runID == "" {
		t.Fatal("precondition: agent activity must own a run")
	}

	if err := activitySvc.OnRunflowCompleted(context.Background(), runID, "done"); err != nil {
		t.Fatalf("OnRunflowCompleted: %v", err)
	}

	payload := readActivityBroadcast(t, conn, "task.activity.updated", func(p map[string]any) bool {
		changes, _ := p["changes"].(map[string]any)
		return p["activity_id"] == activityID && changes["status"] == mindfs.ActivityStatusCompleted
	})
	if payload["task_id"] != taskID {
		t.Fatalf("payload task_id = %v, want %q", payload["task_id"], taskID)
	}
	changes, _ := payload["changes"].(map[string]any)
	if changes["summary"] != "done" {
		t.Fatalf("changes.summary = %v, want done", changes["summary"])
	}
}

// Router 拥有对话流：唤醒 Run 只是「开始」，占位回复必须停在 running，
// 由运行层在真实结算时（settleWorkflowReply）才写成终态。
func TestWebSocket_ActivityStaysRunningAfterWake(t *testing.T) {
	app, svc, rootID, taskID := newActivityWSFixture(t, true)
	conn := dialHub(t, app.GetSessionStreamHub())

	activitySvc, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	activitySvc.SetWorkflowExecutor(fakeActivityWorkflowExecutor{})
	_, agentAct, err := activitySvc.CreateUserActivity(context.Background(), taskID, "跑一下", mindfs.CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if awaitRouterRun(t, svc, rootID, taskID, agentAct.ID) == "" {
		t.Fatal("precondition: agent activity must own a run")
	}

	readActivityBroadcast(t, conn, "task.activity.updated", func(p map[string]any) bool {
		changes, _ := p["changes"].(map[string]any)
		return p["activity_id"] == agentAct.ID && changes["status"] == mindfs.ActivityStatusRunning
	})
	time.Sleep(50 * time.Millisecond)
	stored, err := svc.ListTaskActivities(context.Background(), rootID, taskID)
	if err != nil {
		t.Fatalf("ListTaskActivities: %v", err)
	}
	for _, act := range stored {
		if act.ID == agentAct.ID && act.Status != mindfs.ActivityStatusRunning {
			t.Fatalf("agent reply status = %q, want running until the run settles", act.Status)
		}
	}
}

// Review Focus #4: WebSocket 断线重连。
// Events sent while disconnected are intentionally not replayed; the client
// compensates by refetching over HTTP. This test locks that contract on the
// 任务消息面：断线期间取消的留言不重放，重连后 GET /messages 不再出现它。
func TestWebSocket_ReconnectReceivesMissedUpdates(t *testing.T) {
	app, svc, rootID, taskID := newActivityWSFixture(t)
	// Router 关：留言留在队列不被消费，断线/取消/重拉的时序才确定。
	svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeOff})
	conn := dialHub(t, app.GetSessionStreamHub())
	h := (&HTTPHandler{AppContext: app}).Routes()

	body := `{"root_id":"` + rootID + `","body":"test","workflow_choice":"empty"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	messageID, _ := decodeBody(t, rec)["message"].(map[string]any)["id"].(string)
	if messageID == "" {
		t.Fatal("message id missing")
	}

	_ = conn.Close()

	activitySvc, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	if _, err := activitySvc.CancelTaskMessage(context.Background(), taskID, messageID, rootID); err != nil {
		t.Fatalf("CancelTaskMessage: %v", err)
	}

	// A fresh client is a reconnect: it must be able to reconstruct the latest
	// state through HTTP GET even though it missed the broadcast.
	conn2 := dialHub(t, app.GetSessionStreamHub())
	_ = conn2
	getRec := doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/messages?root_id="+rootID, "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	if strings.Contains(getRec.Body.String(), messageID) {
		t.Fatalf("cancelled message still listed: %s", getRec.Body.String())
	}
}

func TestStreamHubFrozenQueueBlocksAutomaticPopUntilUnfrozen(t *testing.T) {
	hub := NewStreamHub()
	rootID := "root"
	sessionKey := "session"

	hub.EnqueueSessionMessage(rootID, sessionKey, "Session", QueuedUserMessage{
		ID: "first",
		PendingUserMessage: PendingUserMessage{
			Content:   "first message",
			Timestamp: time.Now().UTC(),
		},
	})
	hub.EnqueueSessionMessage(rootID, sessionKey, "Session", QueuedUserMessage{
		ID: "second",
		PendingUserMessage: PendingUserMessage{
			Content:   "second message",
			Timestamp: time.Now().UTC(),
		},
	})

	frozenQueue, frozen := hub.FreezeQueuedSessionMessages(sessionKey)
	if !frozen {
		t.Fatal("expected queue freeze to succeed")
	}
	if len(frozenQueue) != 2 {
		t.Fatalf("expected frozen queue snapshot to contain 2 items, got %d", len(frozenQueue))
	}
	if _, queue, ok := hub.PopQueuedSessionMessage(sessionKey, ""); ok {
		t.Fatal("expected frozen queue to block automatic pop")
	} else if len(queue) != 2 {
		t.Fatalf("expected frozen queue to remain intact, got %d items", len(queue))
	}

	queue, ok := hub.PromoteQueuedSessionMessage(sessionKey, "second")
	if !ok {
		t.Fatal("expected promote to succeed")
	}
	if len(queue) != 2 || queue[0].ID != "second" {
		t.Fatalf("expected promoted item at queue head, got %#v", queue)
	}

	item, queue, ok := hub.PopQueuedSessionMessage(sessionKey, "")
	if !ok {
		t.Fatal("expected promoted queue to be unfrozen")
	}
	if item.ID != "second" {
		t.Fatalf("expected promoted item to pop first, got %q", item.ID)
	}
	if len(queue) != 1 || queue[0].ID != "first" {
		t.Fatalf("expected remaining queue to contain first item, got %#v", queue)
	}
}

func TestStreamHubUnfreezeQueueAllowsAutomaticPop(t *testing.T) {
	hub := NewStreamHub()
	sessionKey := "session"
	hub.EnqueueSessionMessage("root", sessionKey, "Session", QueuedUserMessage{
		ID: "first",
		PendingUserMessage: PendingUserMessage{
			Content:   "first message",
			Timestamp: time.Now().UTC(),
		},
	})
	_, frozen := hub.FreezeQueuedSessionMessages(sessionKey)
	if !frozen {
		t.Fatal("expected queue freeze to succeed")
	}

	unfrozenQueue, changed := hub.UnfreezeQueuedSessionMessages(sessionKey)
	if !changed {
		t.Fatal("expected queue unfreeze to report changed")
	}
	if len(unfrozenQueue) != 1 {
		t.Fatalf("expected unfreeze queue snapshot to contain 1 item, got %d", len(unfrozenQueue))
	}
	item, queue, ok := hub.PopQueuedSessionMessage(sessionKey, "")
	if !ok {
		t.Fatal("expected automatic pop after unfreeze")
	}
	if item.ID != "first" {
		t.Fatalf("expected first item, got %q", item.ID)
	}
	if len(queue) != 0 {
		t.Fatalf("expected empty queue, got %#v", queue)
	}
}

func TestStreamHubSetPendingUserAtUsesProvidedTimestamp(t *testing.T) {
	hub := NewStreamHub()
	want := time.Date(2026, 7, 29, 10, 0, 0, int(456*time.Millisecond), time.UTC)

	pending, _ := hub.SetPendingUserAt("root", "session", "Session", "codex", "gpt-test", "", "", "", "", false, "hello", want)

	if pending == nil {
		t.Fatal("SetPendingUserAt returned nil")
	}
	if !pending.Timestamp.Equal(want) {
		t.Fatalf("pending timestamp = %s, want %s", pending.Timestamp.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

type wsWorkflowRouter struct{ staticRouterAgent }

func (wsWorkflowRouter) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	for _, tool := range req.Tools {
		if tool.Name == "router_start_runflow" {
			_, err := tool.Handler(ctx, json.RawMessage(`{"workflow_id":"workflow-1"}`))
			return mindfs.RouterAgentResult{SessionKey: "ws-router"}, err
		}
	}
	return mindfs.RouterAgentResult{}, fmt.Errorf("missing start tool")
}
func awaitRouterRun(t *testing.T, svc *mindfs.Service, rootID, taskID, id string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	svcAct, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	decision := &mindfs.RouterDecision{ID: "history-" + id, TaskID: taskID, RootID: rootID, TurnID: "turn-" + id, UserActivityID: id, PlaceholderActivityID: id, TriggerKind: mindfs.RouterTriggerUserMessage, UserMessage: &mindfs.RouterUserMessage{ID: id, Body: "start"}, Status: mindfs.RouterDecisionApplying, Actions: []mindfs.RouterAction{{Kind: mindfs.RouterActionRunWorkflow, WorkflowID: "workflow-1", SessionMode: mindfs.RouterSessionModeNew}}}
	if err := archivedRouterStore(t).InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if err := svcAct.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		list, err := svc.ListTaskActivities(ctx, rootID, taskID)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.ID == id && a.RunID != "" {
				return a.RunID
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Router did not bind workflow")
	return ""
}

type wsHeldRunner struct{ release chan struct{} }

func (wsHeldRunner) EnsureWorkflowNodeSession(context.Context, mindfs.WorkflowNodeExecution) (string, error) {
	return "ws-test", nil
}
func (r wsHeldRunner) RunWorkflowNode(ctx context.Context, _ mindfs.WorkflowNodeExecution) (mindfs.WorkflowNodeResult, error) {
	select {
	case <-r.release:
	case <-ctx.Done():
	}
	return mindfs.WorkflowNodeResult{}, ctx.Err()
}
