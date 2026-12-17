package kanban

import (
	"context"
	"strings"
	"testing"
)

// G-ZN：worker_request 回合没有来源用户留言，deliver / answer_waiting 的投递体
// 必须从 task_activities 行读取 —— 放行会让 applier 解引用 nil userAct，
// 在启动恢复重放时把整个进程打崩（pc-wsl 2026-12-15 崩溃循环）。
//
// 2026-12-17 裁决移除了校验层的运行期白名单后，这条边界落在应用层：
// routeActionAllowedWithoutUserActivity 对 worker_request 的 deliver 仍返回
// false（下方两个用例分别钉住它），校验层不再重复拒绝。

func TestWorkerRequestDeliverBlockedAtApplyLayer(t *testing.T) {
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerWorkerRequest), RouterActionDeliver) {
		t.Fatal("deliver must not be allowed without an originating user activity on worker_request")
	}
	brief := &SituationBrief{Trigger: RouterBriefTrigger{Kind: RouterTriggerWorkerRequest}}
	if err := validateRuntimeEventActions(brief, []RouterAction{{
		Kind: RouterActionDeliver, Body: "停掉旧作业", NodeID: "compare",
	}}, RouterConfig{}); err != nil {
		t.Fatalf("validateRuntimeEventActions should no longer whitelist-reject deliver: %v", err)
	}
}

// 已落盘的 applying 决策（校验修复前产生）在启动恢复重放时必须得到明确错误，
// 而不是 panic；决策随后落 failed、事件收尾，崩溃循环终止。
func TestWorkerRequestDeliverWithoutUserActivityIsRejected(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-worker-deliver", "run-worker-deliver", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	decision := &RouterDecision{
		ID: "decision-worker-deliver", TaskID: run.TaskID, RootID: root.ID,
		TurnID: "revt-turn:worker-deliver", TriggerKind: RouterTriggerWorkerRequest,
		Status: RouterDecisionApplying,
		Actions: []RouterAction{{
			Seq: 0, Kind: RouterActionDeliver, Body: "停掉旧作业", NodeID: "build",
		}},
	}
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	err = activity.ApplyRouteActions(ctx, decision)
	if err == nil || !strings.Contains(err.Error(), "requires an originating user activity") {
		t.Fatalf("ApplyRouteActions err = %v, want the missing user activity named", err)
	}
	// 节点仍在跑：拒绝发生在投递之前，没有任何副作用。
	nodes, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil || len(nodes) != 1 || nodes[0].Status != NodeRunRunning {
		t.Fatalf("nodes=%#v err=%v, want the running node untouched", nodes, err)
	}
}

// 防御纵深：即便守卫被绕过，两个 applier 也只返回错误，绝不 panic。
func TestRouteAppliersRejectNilUserActivity(t *testing.T) {
	svc := &ActivityService{}
	decision := &RouterDecision{ID: "decision-nil-user"}
	task := Task{ID: "task-nil-user"}
	state := &routeApplyState{}
	if err := svc.applyRouteDeliver(context.Background(), decision, task, nil, state,
		RouterAction{Kind: RouterActionDeliver, Body: "x", NodeID: "build"}); err == nil {
		t.Fatal("applyRouteDeliver accepted a nil user activity")
	} else if !strings.Contains(err.Error(), "user activity") {
		t.Fatalf("applyRouteDeliver err = %v, want it to name the missing user activity", err)
	}
	if err := svc.applyRouteAnswerWaiting(context.Background(), decision, task, nil, state,
		RouterAction{Kind: RouterActionAnswerWaiting, Body: "x"}); err == nil {
		t.Fatal("applyRouteAnswerWaiting accepted a nil user activity")
	} else if !strings.Contains(err.Error(), "user activity") {
		t.Fatalf("applyRouteAnswerWaiting err = %v, want it to name the missing user activity", err)
	}
}
