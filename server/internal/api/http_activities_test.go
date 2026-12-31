package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

// 任务对话消息入口的共享夹具。旧 /activities 运行时路由已随 Activity 退役
// 删除（入口换到 /api/tasks/{id}/messages，测试见 http_task_messages_test.go）；
// activitiesHandler 仍被 router / workflow 测试复用，保留在这里。
func activitiesHandler(t *testing.T) (http.Handler, *mindfs.Service, string, string) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := mindfs.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(mindfs.NewWriterGate())
	svc.Workflows = mindfs.NewWorkflowStoreAt(t.TempDir())

	// One published workflow so workflow_choice=empty has a real target; the
	// notifier node needs no params and keeps the fixture minimal.
	graph := mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{
		{ID: "done", Name: "done", Kind: mindfs.NodeKindNotify},
	}}
	if _, err := svc.Workflows.CreateDraft(ctx, "workflow-1", "", "tester", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := svc.Workflows.PublishDraft(ctx, "workflow-1", "r1", "tester"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	// Add metadata and fake LLM so the recommender can select workflow-1.
	if err := svc.Workflows.UpdateMeta(ctx, "workflow-1", &mindfs.WorkflowMeta{
		Name:              "Test workflow",
		Description:       "Simple test workflow",
		AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}
	svc.SetWorkflowLLM(fakeWorkflowRecommenderLLM{workflowID: "workflow-1"})

	detail, err := svc.CreateTask(ctx, mindfs.CreateTaskInput{
		RootID: root.ID, Input: "", // empty to avoid triggering background activity goroutine
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// 创建留言会异步派发回合，回合再唤醒 workflow driver。两条都是后台 goroutine，
	// 断言完就拆 TempDir 会撞上「driver 还在写库」。先等回合退出（此时 driver 一定
	// 已注册），再等 driver 空闲。
	t.Cleanup(func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.WaitActivityTurnsIdle(waitCtx)
		_ = svc.WaitRunflowIdle(waitCtx, root.ID, detail.Task.ID)
	})
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: svc}}).Routes()
	return h, svc, root.ID, detail.Task.ID
}
