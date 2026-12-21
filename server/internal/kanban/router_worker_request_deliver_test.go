package kanban

import (
	"context"
	"strings"
	"testing"
)

// legacyDeliverKind 是已退役动作的 kinds 字符串（常量随计划 24 章删除）。
// 生产库里可能还有落库未重放的 deliver 决策，这里钉住重放安全：按未知
// kinds fail-closed，不伪造用户留言、不把进程带崩（G-ZN 崩溃循环的回归）。
const legacyDeliverKind RouterActionKind = "deliver_to_active_run"

func TestLegacyDeliverReplayBlockedAtApplyLayer(t *testing.T) {
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerWorkerRequest), legacyDeliverKind) {
		t.Fatal("retired deliver kind must not gain message-free authority")
	}
	brief := &SituationBrief{Trigger: RouterBriefTrigger{Kind: RouterTriggerWorkerRequest}}
	if err := validateRuntimeEventActions(brief, []RouterAction{{
		Kind: legacyDeliverKind, Body: "停掉旧作业", NodeID: "compare",
	}}, RouterConfig{}); err != nil {
		t.Fatalf("validateRuntimeEventActions should not kind-reject the legacy decision: %v", err)
	}
}

// 已落盘的 applying 决策（deliver 退役前产生）在启动恢复重放时必须得到明确错误，
// 而不是 panic；决策随后落 failed、事件收尾，崩溃循环终止。
func TestLegacyDeliverReplayWithoutUserActivityIsRejected(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-legacy-deliver", "run-legacy-deliver", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	decision := &RouterDecision{
		ID: "decision-legacy-deliver", TaskID: run.TaskID, RootID: root.ID,
		TurnID: "revt-turn:legacy-deliver", TriggerKind: RouterTriggerWorkerRequest,
		Status: RouterDecisionApplying,
		Actions: []RouterAction{{
			Seq: 0, Kind: legacyDeliverKind, Body: "停掉旧作业", NodeID: "build",
		}},
	}
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = activity.ApplyRouteActions(ctx, decision)
	if err == nil || !strings.Contains(err.Error(), "requires an originating user activity") {
		t.Fatalf("ApplyRouteActions err = %v, want the missing user activity named", err)
	}
	// 拒绝发生在投递之前：节点不受影响。
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil || len(nodes) != 1 || nodes[0].Status != RunflowNodeRunning {
		t.Fatalf("nodes=%#v err=%v, want the running node untouched", nodes, err)
	}
}

// 防御纵深：没有触发留言时，answer_ask 的守卫不得把 Worker 的 Ask 当作用户答复。
func TestRouteAppliersRejectNilUserActivity(t *testing.T) {
	svc := &ActivityService{}
	decision := &RouterDecision{ID: "decision-nil-user"}
	task := Task{ID: "task-nil-user"}
	state := &routeApplyState{}
	if err := svc.applyRouteAnswerWaiting(context.Background(), decision, task, nil, state,
		RouterAction{Kind: RouterActionAnswerWaiting, Body: "x"}); err == nil {
		t.Fatal("applyRouteAnswerWaiting accepted a nil user activity")
	} else if !strings.Contains(err.Error(), "user activity") {
		t.Fatalf("applyRouteAnswerWaiting err = %v, want it to name the missing user activity", err)
	}
}