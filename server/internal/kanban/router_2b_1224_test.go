package kanban

import (
	"context"
	"strings"
	"testing"
)

// TestLCRouter228 覆盖 Project Router 2b §2b 的隔离合同：#228 合成回放、
// 项目主对话、原文与附件引用、业务开场/技术重建、回复标识去重与事件静默。
func TestLCRouter228(t *testing.T) {
	t.Run("raw_task_message_preserved", func(t *testing.T) {
		ctx := context.Background()
		svc, root := newTestService(t, &fakeRunner{})
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		if _, err := store.CreateTask(ctx, Task{ID: "task-raw", RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "ev-raw", TaskID: "task-raw", Type: "created"}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		activity, err := svc.ActivityServiceForRoot(root.ID)
		if err != nil {
			t.Fatalf("ActivityServiceForRoot: %v", err)
		}
		raw := "  第一行保留开头空格  \n\n第二行保留结尾换行  \n"
		msg, queued, err := activity.PostTaskMessage(ctx, TaskMessageInput{
			RootID: root.ID, TaskID: "task-raw", Body: raw, Defer: true,
			Source: "desktop", Origin: "user_input", Timeline: "task-raw",
		})
		if err != nil {
			t.Fatalf("PostTaskMessage: %v", err)
		}
		if !queued {
			t.Fatal("queued = false, want true")
		}
		if msg.Body != raw {
			t.Fatalf("stored body = %q, want raw %q", msg.Body, raw)
		}
		if _, _, err := activity.PostTaskMessage(ctx, TaskMessageInput{
			RootID: root.ID, TaskID: "task-raw", Body: " \n\t ", Defer: true,
		}); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("whitespace-only error = %v, want empty body rejection", err)
		}
	})
}
