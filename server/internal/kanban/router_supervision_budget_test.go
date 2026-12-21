package kanban

import (
	"context"
	"testing"
	"time"
)

// 动作预算体系已按 2026-12-17 重设计裁决移除（spec：「除禁区外，不用细粒度
// 流程白名单、动作次数限制或重复审批限制 Router 的流程选择」）。预算持久化
// 子系统（暂停事实 / recheck 定时清理）随强制一并删除；用量水位
// （supervisionActionUsage）保留为观测展示。本文件钉「没有上限」：观测水位
// 用尽不再拦写入动作与重试，取消类动作不再互斥。

func exhaustedSupervisionBrief(taskStatus string) *SituationBrief {
	failed := SupervisionNodeState{
		NodeID: "agent-1", RunflowNodeID: "nr-3", NodeKind: NodeKindAgent,
		Status: RunflowNodeFail, RetriesUsed: 9, FailureKind: SupervisionFailureRetryable,
	}
	return &SituationBrief{
		Task: RouterBriefTask{ID: "task-1", Status: taskStatus},
		Supervision: &SupervisionObservation{
			Mode: RouterSupervisionOn, RunID: "run-1", TaskID: "task-1", TaskStatus: taskStatus,
			OpenNodes:      []SupervisionNodeState{failed},
			FailedNodes:    []SupervisionNodeState{failed},
			ActionsThisRun: 30, ActionsLastHour: 40,
		},
	}
}

// 配置默认值保留：观测块里的 retries_left / 预算水位仍按同一组默认计算展示。
func TestSupervisionBudgetDefaultsPerRunAndHour(t *testing.T) {
	off := RouterSupervisionConfig{}.Normalized()
	if off.MaxRetriesPerNode != defaultSupervisionMaxRetriesPerNode {
		t.Fatalf("default retries = %d, want %d", off.MaxRetriesPerNode, defaultSupervisionMaxRetriesPerNode)
	}
	if off.MaxActionsPerRun != defaultSupervisionMaxActionsPerRun {
		t.Fatalf("default actions/run = %d, want %d", off.MaxActionsPerRun, defaultSupervisionMaxActionsPerRun)
	}
	if off.MaxActionsPerHour != defaultSupervisionMaxActionsPerHour {
		t.Fatalf("default actions/hour = %d, want %d", off.MaxActionsPerHour, defaultSupervisionMaxActionsPerHour)
	}
	on := RouterSupervisionConfig{Mode: RouterSupervisionOn, MaxRetriesPerNode: 1, MaxActionsPerHour: 3}.Normalized()
	if on.Mode != RouterSupervisionOn || on.MaxRetriesPerNode != 1 || on.MaxActionsPerHour != 3 {
		t.Fatalf("explicit budgets not preserved: %+v", on)
	}
}

// 观测水位全部用尽时，写入动作与重试都不再被预算拦下 —— 校验只保留目标解析、
// 转录证据与审批保护边界。
func TestSupervisionActionCeilingsNoLongerBlockWriteActions(t *testing.T) {
	brief := exhaustedSupervisionBrief(StatusCancelled)
	actions := []RouterAction{
		{Kind: RouterActionNotifyUser, Body: "agent-1 连续失败", Seq: 0},
		{Kind: RouterActionRetryNode, NodeID: "agent-1", RunflowNodeID: "nr-3", Reason: "agent-1", Seq: 1},
	}
	if err := validateSupervisionActions(brief, actions, RouterConfig{}); err != nil {
		t.Fatalf("exhausted action budgets still block write actions: %v", err)
	}
}

// 每节点重试预算不再拦重试：观测里 retries_left=0、RetriesUsed 远超默认值，
// 只要目标是本 Run 的失败节点，retry_node 就合法。
func TestSupervisionRetryPerNodeBudgetNoLongerBlocks(t *testing.T) {
	brief := exhaustedSupervisionBrief(StatusCancelled)
	actions := []RouterAction{{Kind: RouterActionRetryNode, NodeID: "agent-1", RunflowNodeID: "nr-3", Reason: "agent-1", Seq: 0}}
	if err := validateSupervisionActions(brief, actions, RouterConfig{}); err != nil {
		t.Fatalf("retry beyond per-node budget still blocked: %v", err)
	}
}

// 取消不再是排他收口：cancel 与 resume_run / 其它写入动作同轮合法。
func TestSupervisionCancelActionsNoLongerExclusive(t *testing.T) {
	brief := exhaustedSupervisionBrief(StatusCancelled)
	actions := []RouterAction{
		{Kind: RouterActionResumeRun, Seq: 0},
		{Kind: RouterActionCancelNode, RunflowNodeID: "nr-3", Reason: "停这条 lane", Seq: 1},
	}
	if err := validateSupervisionActions(brief, actions, RouterConfig{}); err != nil {
		t.Fatalf("cancel exclusivity still enforced: %v", err)
	}
}

// seedSupervisionActions 造一个已应用的决策，里面 n 个副作用动作 —— 刻意放在同
// 一小时内，让窗口聚合逻辑可被精确断言（用量水位仍按持久化决策现算）。
func seedSupervisionActions(t *testing.T, f *coordinateFixture, runID string, trigger RouterTriggerKind, n int) {
	t.Helper()
	seedSupervisionActionsAt(t, f, runID, trigger, n, time.Now().UTC().Add(-time.Minute))
}

func seedSupervisionActionsAt(t *testing.T, f *coordinateFixture, runID string, trigger RouterTriggerKind, n int, at time.Time) {
	t.Helper()
	actions := make([]RouterAction, 0, n)
	for i := 0; i < n; i++ {
		actions = append(actions, RouterAction{Kind: RouterActionNotifyUser, Body: "supervision", Purpose: "supervision", Seq: i})
	}
	decision := &RouterDecision{
		ID: "decision-budget-seed", RootID: f.root.ID, TaskID: "task-1", TurnID: "turn-budget-seed",
		TriggerKind: trigger, TriggerRef: runID, Status: RouterDecisionApplied,
		BriefHash: "seed", Actions: actions,
	}
	if err := f.router.store.InsertDecision(context.Background(), decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
}
