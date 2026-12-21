package kanban

// S12 任务状态投影验收（计划 2026-12-19 §19 的 A01 / A02）：
//
//   - A01：未开始任务 = pending + 空 started_at；started_at 只在执行真正开始时回填，
//     重复进入 running 不移动它。
//   - A02：运行中任务被中断后回到待处理（paused 在公开四态里映射为 pending），
//     绝不变成 cancelled；started_at 保留 —— 中断后的任务是「待处理」，不是「未开始」。

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

func TestTaskProjectionKeepsStartedAtEmptyForUnstartedTask(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("s12-started-root", "s12-started-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	if _, err := store.CreateTask(ctx,
		Task{ID: "task-unstarted", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "task-unstarted-created", TaskID: "task-unstarted", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// 未开始：pending + started_at 为空，公开投影同样是 pending。
	got, err := store.GetTask(ctx, "task-unstarted")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != StatusPending {
		t.Fatalf("Status = %q, want pending", got.Status)
	}
	if got.StartedAt != "" {
		t.Fatalf("StartedAt = %q, want empty for an unstarted task", got.StartedAt)
	}
	if public := got.PublicState(); public.Status != StatusPending || public.StartedAt != "" {
		t.Fatalf("PublicState = %+v, want pending with empty started_at", public)
	}

	// TaskDetail 与 GetTask 同源：详情里的 started_at 同样为空。
	detail, err := store.GetDetail(ctx, "task-unstarted")
	if err != nil {
		t.Fatalf("GetDetail: %v", err)
	}
	if detail.Task.StartedAt != "" {
		t.Fatalf("TaskDetail.StartedAt = %q, want empty until execution starts", detail.Task.StartedAt)
	}

	// 执行开始：running 回填 started_at，公开投影转为 running。
	if err := store.UpdateTaskStatus(ctx, "task-unstarted", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus(running): %v", err)
	}
	running, err := store.GetTask(ctx, "task-unstarted")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if running.StartedAt == "" {
		t.Fatal("StartedAt still empty after execution started")
	}
	if public := running.PublicState(); public.Status != StatusRunning {
		t.Fatalf("PublicState = %q, want running", public.Status)
	}

	// 重复进入 running 不移动 started_at：开始时间只记第一次。
	if err := store.UpdateTaskStatus(ctx, "task-unstarted", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus(running again): %v", err)
	}
	again, err := store.GetTask(ctx, "task-unstarted")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if again.StartedAt != running.StartedAt {
		t.Fatalf("StartedAt moved on repeated running: %q -> %q", running.StartedAt, again.StartedAt)
	}
}

func TestInterruptedRunningTaskReturnsToPendingWithoutCancelling(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("s12-interrupt-root", "s12-interrupt-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	if _, err := store.CreateTask(ctx,
		Task{ID: "task-interrupt", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "task-interrupt-created", TaskID: "task-interrupt", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	svc := NewService(testRoots{root: root})
	svc.stores = map[string]*TaskStore{root.ID: store}

	// 直连任务进入执行：running + started_at 已记录 + 一条在飞回复。
	if err := store.UpdateTaskStatus(ctx, "task-interrupt", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus(running): %v", err)
	}
	running, err := store.GetTask(ctx, "task-interrupt")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if running.StartedAt == "" {
		t.Fatal("running task must record started_at")
	}
	activities := NewActivityStore(store.db)
	if err := activities.Insert(ctx, &TaskActivity{
		ID: "reply-live", TaskID: "task-interrupt", RootID: root.ID,
		Type: ActivityTypeAgentReply, Role: RoleAgent, Author: "agent",
		Body: "正在执行中", Status: ActivityStatusRunning,
	}); err != nil {
		t.Fatalf("insert live reply: %v", err)
	}

	// 中断 = Pause：先打断当前回合，任务头落 paused（公开 pending），不取消。
	detail, err := svc.Pause(ctx, MoveInput{RootID: root.ID, TaskID: "task-interrupt", Reason: "用户打断"})
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	got, err := store.GetTask(ctx, "task-interrupt")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != StatusPending {
		t.Fatalf("Status = %q, want paused", got.Status)
	}
	if got.Status == StatusCancelled {
		t.Fatal("interrupted task must not be cancelled")
	}
	if public := got.PublicState(); public.Status != StatusPending {
		t.Fatalf("PublicState = %q, want pending (interrupted task is not cancelled)", public.Status)
	}
	if detail.Task.Status != StatusPending || detail.Task.PublicState().Status != StatusPending {
		t.Fatalf("TaskDetail = %+v, want paused/pending", detail.Task)
	}
	// started_at 保留：中断后的任务是「待处理」，不是「未开始」。
	if got.StartedAt == "" || got.StartedAt != running.StartedAt {
		t.Fatalf("StartedAt = %q, want preserved %q", got.StartedAt, running.StartedAt)
	}

	// 在飞回复结算成 cancelled，不留 running 悬挂。
	reply, err := activities.Get(ctx, "reply-live")
	if err != nil {
		t.Fatalf("Get reply: %v", err)
	}
	if reply.Status != ActivityStatusCancelled {
		t.Fatalf("reply status = %q, want cancelled after interrupt", reply.Status)
	}

	// 中断可见：落了 task_paused 事件。
	events, err := store.ListEvents(ctx, "task-interrupt")
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	foundPaused := false
	for _, e := range events {
		if e.Type == "task_paused" {
			foundPaused = true
		}
	}
	if !foundPaused {
		t.Fatal("task_paused event missing after interrupt")
	}

	// 中断不是死刑：Resume 回到 running，started_at 不动。
	resumed, err := svc.Resume(ctx, MoveInput{RootID: root.ID, TaskID: "task-interrupt", Reason: "继续"})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Task.Status != StatusRunning {
		t.Fatalf("resumed status = %q, want running", resumed.Task.Status)
	}
	if resumed.Task.StartedAt != running.StartedAt {
		t.Fatalf("resumed StartedAt = %q, want unchanged %q", resumed.Task.StartedAt, running.StartedAt)
	}
}
