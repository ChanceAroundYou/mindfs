package kanban

// 回复结算：运行中进度不改写回复、项目状态回写结算回复。
// 从 activity_service_test.go 拆出（硬线 500，2026-11-22）。

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Router 拥有对话流：节点进度只改这一轮回复的正文，绝不新增活动行。
func TestService_WorkflowReplyProgressStaysOnRouterReply(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)

	userAct, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "跑一下", CommentWorkflowChoiceEmpty, nil, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	run, err := f.tasks.RunflowByID(ctx, agentAct.RunID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	run.Graph = WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "step-1", Name: "分析", Kind: NodeKindNotify},
		{ID: "step-2", Name: "收尾", Kind: NodeKindNotify},
	}}
	if err := f.service.activities.UpdateStatus(ctx, agentAct.ID, ActivityStatusRunning, nil); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}

	svc := NewService(testRoots{root: f.root})
	svc.SetActivityBroadcaster(f.broadcast)
	svc.updateWorkflowReplyProgress(ctx, f.service.tasks, run, "step-1")

	stored, err := f.service.activities.Get(ctx, agentAct.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Body != "步骤 1/2: 分析" {
		t.Fatalf("body = %q, want 步骤 1/2: 分析", stored.Body)
	}
	list, err := f.service.activities.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("activities = %d, want 2 (user + one router reply); node progress must not append rows", len(list))
	}
	if list[0].ID != userAct.ID || list[1].ID != agentAct.ID {
		t.Fatalf("unexpected activity order: %#v", list)
	}
}

// 任务进入真实终态时，Router 把结果结算到这一轮的回复上（completed/failed）。
// 运行中不结算；节点停在 pending（等待）也不是结算——等待由 pending_asks/审批载荷表达。
func TestService_ProjectWorkflowTaskStatusSettlesRouterReply(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name           string
		nodeState      string
		nodeStatus     string
		pendingReason  string
		output         map[string]any
		wantStatus     string
		wantInSum      string
		wantTaskStatus string
	}{
		{"success", RunflowNodeSuccess, RunflowNodeSuccess, "", map[string]any{"summary": "改完了"}, ActivityStatusCompleted, "转述摘要尚未生成", StatusPending},
		// 一轮失败仍回到待处理：回复行照实标 failed 并带原因（证据），任务不封板，
		// 用户可以接着发消息重试或由 Router 接手（2026-11-19 用户现场：一次 502
		// 把任务扔进了取消）。
		{"fail", RunflowNodeFail, RunflowNodeFail, "", map[string]any{"error": "测试没过"}, ActivityStatusFailed, "测试没过", StatusPending},
		// 等答复的节点停在 pending + awaiting_answer：任务头保持 pending 可继续驱动，
		// 回复行保持 waiting_user（消息状态，不在任务状态收敛范围内）。
		{"waiting_answer", RunflowNodePending, RunflowNodePending, RunflowNodePendingReasonAwaitingAnswer, map[string]any{"reason": "缺权限"}, ActivityStatusWaitingUser, "缺权限", StatusPending},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := setupActivityService(t)
			_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "跑一下", CommentWorkflowChoiceEmpty, nil, TurnSelection{})
			if err != nil {
				t.Fatalf("CreateUserActivity: %v", err)
			}
			run, err := f.tasks.RunflowByID(ctx, agentAct.RunID)
			if err != nil {
				t.Fatalf("RunflowByID: %v", err)
			}
			if err := f.service.activities.UpdateStatus(ctx, agentAct.ID, ActivityStatusRunning, nil); err != nil {
				t.Fatalf("UpdateStatus: %v", err)
			}
			run.NodeStates["agent-1"] = tc.nodeState
			run.NodeOutputs["agent-1"] = tc.output
			if err := f.tasks.UpsertRunflowNode(ctx, RunflowNode{
				ID: run.ID + ":agent-1::1:1", RunID: run.ID, NodeID: "agent-1",
				Status: tc.nodeStatus, PendingReason: tc.pendingReason, Output: tc.output, FinishedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("UpsertRunflowNode: %v", err)
			}

			svc := NewService(testRoots{root: f.root})
			svc.SetActivityBroadcaster(f.broadcast)
			if err := svc.projectWorkflowTaskStatus(ctx, f.service.tasks, run); err != nil {
				t.Fatalf("projectWorkflowTaskStatus: %v", err)
			}
			stored, err := f.service.activities.Get(ctx, agentAct.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if stored.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", stored.Status, tc.wantStatus)
			}
			if tc.wantInSum != "" && !strings.Contains(stored.Summary, tc.wantInSum) {
				t.Fatalf("summary = %q, want it to contain %q", stored.Summary, tc.wantInSum)
			}
			// 看板卡片读的是任务行上的结果摘要：不写它，任务列表就只能看到
			// 用户原始需求，和对话里的结果对不上。
			task, err := f.service.tasks.GetTask(ctx, "task-1")
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			if task.Status != tc.wantTaskStatus {
				t.Fatalf("task status = %q, want %q", task.Status, tc.wantTaskStatus)
			}
			if tc.wantInSum != "" && !strings.Contains(task.ResultSummary, tc.wantInSum) {
				t.Fatalf("task result summary = %q, want it to contain %q", task.ResultSummary, tc.wantInSum)
			}
		})
	}
}
