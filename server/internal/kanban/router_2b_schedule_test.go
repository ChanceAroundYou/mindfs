package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type blockingRouterAgent2B struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *blockingRouterAgent2B) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.once.Do(func() { close(a.started) })
	select {
	case <-a.release:
		return RouterAgentResult{}, errors.New("blocking test agent released")
	case <-ctx.Done():
		return RouterAgentResult{}, ctx.Err()
	}
}

func (a *blockingRouterAgent2B) CloseRouterSession(ctx context.Context, rootID, sessionKey string) error {
	return nil
}

// TestLCRouter228ScheduleRegistration 验证真实调度入口在入队/排程时先登记完整
// 原文元数据与待答用户输入，再启动 Router 回合（不依赖摘要 brief 的截断体）。
func TestLCRouter228ScheduleRegistration(t *testing.T) {
	ResetRouterTurnScopeForTest()
	t.Cleanup(ResetRouterTurnScopeForTest)
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
	agent := &blockingRouterAgent2B{started: make(chan struct{}), release: make(chan struct{})}
	svc.SetRouterAgent(agent)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(agent.release) }) }
	t.Cleanup(release)
	rs := svc.RouterServiceForRoot(root.ID)
	if rs == nil {
		t.Fatal("RouterServiceForRoot returned nil")
	}
	t.Cleanup(rs.Close)

	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	const taskID = "task-2b-schedule"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "ev-2b-schedule", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	raw := "  调度登记原文保留尾部空格  \n"
	attachments := []ProjectDialogAttachment{
		{Order: 5, Kind: "image", Name: "二", Ref: "att-2"},
		{Order: 1, Kind: "file", Name: "一", Ref: "att-1"},
	}
	msg, queued, err := activity.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: taskID, Body: raw,
		ClientMessageID: "c-schedule", ReplyID: "reply-schedule", ReplyToID: "reply-prev",
		Source: "desktop", Origin: "user_input", Timeline: taskID,
		Attachments: attachments,
	})
	if err != nil || !queued {
		t.Fatalf("PostTaskMessage = %+v queued=%v err=%v", msg, queued, err)
	}
	// 调度在返回前已登记完整原文/附件/来源与待答用户输入。
	meta, ok := LookupRouterTurnMessageMeta(msg.ID)
	if !ok {
		t.Fatalf("scheduling did not register turn meta for %s", msg.ID)
	}
	if meta.RawBody != raw || meta.ReplyID != "reply-schedule" || meta.ReplyToID != "reply-prev" ||
		meta.Source != "desktop" || meta.Origin != "user_input" || meta.Timeline != taskID ||
		meta.TaskID != taskID || meta.ContextKey != ProjectTaskContextKey(taskID) ||
		meta.TurnID != "msg:"+msg.ID {
		t.Fatalf("registered meta = %+v", meta)
	}
	if len(meta.Attachments) != 2 || meta.Attachments[0].Ref != "att-2" || meta.Attachments[0].Order != 1 ||
		meta.Attachments[1].Ref != "att-1" || meta.Attachments[1].Order != 2 {
		t.Fatalf("registered attachments = %+v, want normalized order", meta.Attachments)
	}
	ledger := routerReplyLedgerForDB(store.db)
	pending, err := ledger.PendingUserInputs(ctx, root.ID, taskID)
	if err != nil || len(pending) != 1 || pending[0].MessageID != msg.ID || pending[0].Body != raw ||
		pending[0].Source != "desktop" || pending[0].State != "pending" {
		t.Fatalf("pending after scheduling = %+v err=%v", pending, err)
	}
	select {
	case <-agent.started:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled router turn did not start")
	}
	// 释放阻塞的假 agent，等待 lane 收尾后再清理临时库。
	release()
	waitRouterLaneIdle(t, rs, taskID, false)
}
