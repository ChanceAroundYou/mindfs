package kanban

import (
	"context"
	"strings"
	"testing"
)

// 这些用例钉住 Situation Brief 的「运行时事实」合同：Router 只凭 brief 判断
// 留言该投给谁、该不该重试，因此 brief 不能自相矛盾。
//
// 现场（2026-12-05 #155 03:15:08Z）：latest_run.waiting_user_nodes=['fix']，
// 但 node_summary.waiting_user=0、fix.status=fail —— waiting 列表取的是所有
// 历史尝试，而不是每个节点的最新一次。

func briefDeliveryGraph() WorkflowDefinition {
	return WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "fix", Kind: NodeKindAgent, Params: map[string]any{"prompt": "修复"},
	}}}
}

func upsertBriefAttempt(t *testing.T, store *TaskStore, runID, nodeID string, attempt int, status, sessionKey string) {
	t.Helper()
	err := store.UpsertWorkflowNodeRun(context.Background(), NodeRun{
		ID:         workflowNodeRunID(runID, nodeID, "", 0, attempt),
		RunID:      runID,
		NodeID:     nodeID,
		Attempt:    attempt,
		Status:     status,
		SessionKey: sessionKey,
	})
	if err != nil {
		t.Fatalf("UpsertWorkflowNodeRun(%s a%d): %v", nodeID, attempt, err)
	}
}

func briefFixture(t *testing.T) (*TaskStore, *Service, *WorkflowRun) {
	t.Helper()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-brief-delivery", "run-brief-delivery", briefDeliveryGraph())
	return store, svc, run
}

// buildDeliveryBrief 必须在准备完 NodeRun 之后调用：brief 是快照，先取快照
// 再补夹具只会测到空世界。
func buildDeliveryBrief(t *testing.T, store *TaskStore, svc *Service, taskStatus string) *SituationBrief {
	t.Helper()
	ctx := context.Background()
	if taskStatus != "" {
		if err := store.UpdateTaskStatus(ctx, "task-brief-delivery", taskStatus, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
	}
	task, err := store.GetTask(ctx, "task-brief-delivery")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	brief, err := buildSituationBrief(ctx, store, svc.Workflows, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	return brief
}

// 旧尝试停在 waiting_user、新尝试已经失败：waiting 列表必须按最新尝试算空，
// 否则 Router 会去答复一个早已不存在的等待。
func TestBriefWaitingNodesUseLatestAttempt(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, NodeRunWaitingUser, "sess-1")
	upsertBriefAttempt(t, store, run.ID, "fix", 2, NodeRunFail, "sess-2")
	brief := buildDeliveryBrief(t, store, svc, StatusWaitingUser)

	if got := brief.LatestRun.WaitingUserNodes; len(got) != 0 {
		t.Fatalf("waiting_user_nodes = %v, want empty: the waiting row is a superseded attempt", got)
	}
	if got := brief.LatestRun.NodeSummary["waiting_user"]; got != 0 {
		t.Fatalf("node_summary.waiting_user = %d, want 0", got)
	}
	if got := brief.LatestRun.FailedNodes; len(got) != 1 || got[0] != "fix" {
		t.Fatalf("failed_nodes = %v, want [fix]", got)
	}
	if brief.LatestRun.Outcome != StatusFail {
		t.Fatalf("latest_run.outcome = %q, want fail (task.status is a different fact)", brief.LatestRun.Outcome)
	}
	if brief.Delivery == nil || brief.Delivery.Recommended != "retry" {
		t.Fatalf("delivery = %+v, want retry for a failed run", brief.Delivery)
	}
	if len(brief.Delivery.Nodes) != 1 || brief.Delivery.Nodes[0] != "fix" {
		t.Fatalf("delivery.nodes = %v, want [fix]", brief.Delivery.Nodes)
	}
}

func TestBriefWaitingNodeRecommendsAnswer(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, NodeRunWaitingUser, "sess-1")
	brief := buildDeliveryBrief(t, store, svc, StatusWaitingUser)

	if got := brief.LatestRun.WaitingUserNodes; len(got) != 1 || got[0] != "fix" {
		t.Fatalf("waiting_user_nodes = %v, want [fix]", got)
	}
	if brief.Delivery == nil || brief.Delivery.Recommended != "answer" {
		t.Fatalf("delivery = %+v, want answer", brief.Delivery)
	}
	if len(brief.Delivery.Nodes) != 1 || brief.Delivery.Nodes[0] != "fix" {
		t.Fatalf("delivery.nodes = %v, want [fix]", brief.Delivery.Nodes)
	}
}

func TestBriefRunningNodeRecommendsDeliver(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, NodeRunRunning, "sess-1")
	brief := buildDeliveryBrief(t, store, svc, StatusRunning)

	if brief.ActiveExecution == nil {
		t.Fatal("active_execution missing while an agent node is running")
	}
	if len(brief.ActiveExecution.CurrentNodes) != 1 || !brief.ActiveExecution.CurrentNodes[0].SessionPresent {
		t.Fatalf("current_nodes = %+v, want one node with a session", brief.ActiveExecution.CurrentNodes)
	}
	if brief.Delivery == nil || brief.Delivery.Recommended != "deliver" {
		t.Fatalf("delivery = %+v, want deliver", brief.Delivery)
	}
}

// 节点在跑但还没建会话：进程重启后就是这个现场。brief 必须把它报出来并标
// session_present=false，而不是把 current_nodes 清空 —— 清空会让 Router 以为
// 「没有活动执行」，转而去新开一轮。
func TestBriefRunningNodeWithoutSessionIsReportedNotDeliverable(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, NodeRunRunning, "")
	brief := buildDeliveryBrief(t, store, svc, StatusRunning)

	if brief.ActiveExecution == nil {
		t.Fatal("active_execution missing: a running node is still an active execution without a session")
	}
	if len(brief.ActiveExecution.CurrentNodes) != 1 {
		t.Fatalf("current_nodes = %+v, want the running node listed", brief.ActiveExecution.CurrentNodes)
	}
	if brief.ActiveExecution.CurrentNodes[0].SessionPresent {
		t.Fatalf("current_nodes[0].session_present = true, want false")
	}
	if brief.Delivery == nil || brief.Delivery.Recommended != "wait" {
		t.Fatalf("delivery = %+v, want wait", brief.Delivery)
	}
	if brief.Delivery.Reason == "" || !strings.Contains(brief.Delivery.Reason, "会话") {
		t.Fatalf("delivery.reason = %q, want it to explain the missing session", brief.Delivery.Reason)
	}
}

// 有会话但节点没在跑的终态 Run：没有可投递目标，delivery 必须明确说 none，
// 而不是让模型去猜。
func TestBriefSettledRunRecommendsNone(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, NodeRunSuccess, "sess-1")
	brief := buildDeliveryBrief(t, store, svc, StatusWaitingUser)

	if brief.ActiveExecution != nil {
		t.Fatalf("active_execution = %+v, want nil for a settled run", brief.ActiveExecution)
	}
	if brief.LatestRun.Outcome != StatusSuccess {
		t.Fatalf("latest_run.outcome = %q, want success", brief.LatestRun.Outcome)
	}
	if brief.Delivery == nil || brief.Delivery.Recommended != "none" {
		t.Fatalf("delivery = %+v, want none", brief.Delivery)
	}
}

// 工具层必须在同一回合内拒绝「投给没有会话的节点」，而不是记下来等回合
// 结束整轮 rejected —— 后者会把用户留言连同 say 一起丢掉。
func TestDeliverTargetRejectsRunningNodeWithoutSession(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, NodeRunRunning, "")
	brief := buildDeliveryBrief(t, store, svc, StatusRunning)

	env := &routerToolEnv{brief: brief, store: store}
	err := env.deliverTargetError("", false)
	if err == nil || !strings.Contains(err.Error(), "还没有会话") {
		t.Fatalf("deliverTargetError = %v, want a clear no-session refusal", err)
	}
}

// 决策重放会绕过工具层，validateRouterActions 必须独立拒绝同样的动作。
func TestValidateRejectsDeliverToNodeWithoutSession(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{ID: "task-1", Status: StatusRunning},
		ActiveExecution: &RouterBriefExecution{CurrentNodes: []RouterBriefNode{{
			NodeID: "fix", Status: NodeRunRunning, SessionPresent: false,
		}}},
	}
	actions := []RouterAction{{Kind: RouterActionDeliver, Body: "继续"}}
	if err := validateRouterActions(brief, actions, RouterConfig{}.Normalized()); err == nil {
		t.Fatal("deliver to a node without a session must be rejected")
	}
	brief.ActiveExecution.CurrentNodes[0].SessionPresent = true
	if err := validateRouterActions(brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("deliver to a bound node must pass: %v", err)
	}
}