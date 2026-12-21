package kanban

import (
	"context"
	"strings"
	"testing"
)

func TestRouterApplyFailedDeliveryFinishesUnusedPlaceholder(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sayFirst bool
	}{
		{"unused", false},
		// say 不再认领占位行：先应用一条回复也不改变投递失败后的收尾。
		{"say_applied_placeholder_still_unused", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, svc, run, root := newWorkflowCommentFixture(t, "task-apply", "run-apply", workflowCommentTestGraph)
			activity, err := svc.ActivityServiceForRoot(root.ID)
			if err != nil {
				t.Fatal(err)
			}
			user, err := activity.QueueUserActivity(ctx, run.TaskID, "补充要求", CommentWorkflowChoiceEmpty, nil)
			if err != nil {
				t.Fatal(err)
			}
			task, err := store.GetTask(ctx, run.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			reply := activity.newAgentActivity(task, CommentWorkflowChoiceEmpty)
			if err := activity.activities.Insert(ctx, reply); err != nil {
				t.Fatal(err)
			}
			decision := &RouterDecision{
				ID: "decision-apply", TaskID: task.ID, RootID: root.ID, TurnID: "msg:" + user.ID,
				UserActivityID: user.ID, PlaceholderActivityID: reply.ID, Status: RouterDecisionApplying,
			}
			const say = "正在核实节点状态"
			if tc.sayFirst {
				decision.Actions = append(decision.Actions, RouterAction{Kind: RouterActionSay, Body: say})
			}
			// 原 deliver 用例改挂 send_to_node：run 里还没有任何节点行，
			// apply 层按真实节点事实拒绝，占位回复随之收尾为 failed。
			decision.Actions = append(decision.Actions, RouterAction{Seq: len(decision.Actions), Kind: RouterActionSendToNode, Body: user.Body, NodeID: "build"})
			if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
				t.Fatal(err)
			}
			err = activity.ApplyRouteActions(ctx, decision)
			const reason = "has no attempt yet"
			if err == nil || !strings.Contains(err.Error(), reason) {
				t.Fatalf("ApplyRouteActions error = %v, want store rejection", err)
			}
			got := reloadTestActivity(t, store, reply.ID)
			// 投递失败把「还没用上」的占位回复收尾成失败，原因进 summary。
			// say 动作零行副作用：即便先应用了一条回复，占位行也保持未认领，
			// 收尾照常发生；task_activities 不为这轮回复落任何行。
			if got.Status != ActivityStatusFailed || !strings.Contains(got.Summary, reason) || got.Hidden {
				t.Errorf("reply=%#v, want failed placeholder with the rejection reason", got)
			}
			if tc.sayFirst {
				assertNoDecisionReplyRows(t, store, task.ID, decision.ID)
			}
			runs, err := store.ListRunflowsForTask(ctx, task.ID)
			if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
				t.Fatalf("runs=%#v err=%v", runs, err)
			}
			nodes, err := store.ListRunflowNodes(ctx, run.ID)
			if err != nil || len(nodes) != 0 {
				t.Fatalf("unexpected execution: nodes=%#v err=%v", nodes, err)
			}
			requests, err := store.ListOpenWorkflowComments(ctx, task.ID)
			if err != nil || len(requests) != 0 {
				t.Fatalf("unexpected delivery: requests=%#v err=%v", requests, err)
			}
		})
	}
}
