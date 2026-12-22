package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSettlementConsumedMessage(t *testing.T) {
	for _, kind := range []RouterTriggerKind{RouterTriggerTurnSettled, RouterTriggerRunSettled} {
		t.Run(string(kind), func(t *testing.T) {
			ctx := context.Background()
			store, activity, d, _ := answerDecisionFixture(t, "task-anchor", "run-anchor", "decision-anchor")
			d.TriggerKind, d.TriggerRef = kind, "run-anchor"
			d.UserActivityID, d.UserMessage = "msg-consumed", nil
			insertUserMessageDecision(t, store, d.TaskID, d.RootID, d.UserActivityID, "原始留言", time.Now())
			d.Actions = []RouterAction{{Kind: RouterActionSay, Purpose: "summary", Body: "验收结果"}}
			if err := NewRouterStore(store.db).InsertDecision(ctx, d); err != nil {
				t.Fatal(err)
			}
			if err := activity.ApplyRouteActions(ctx, d); err != nil {
				t.Fatal(err)
			}
			task, err := store.GetTask(ctx, d.TaskID)
			if err != nil || task.ResultSummary != "验收结果" {
				t.Fatalf("summary=%q err=%v", task.ResultSummary, err)
			}
			if _, err := activity.activities.Get(ctx, d.UserActivityID); !errors.Is(err, ErrActivityNotFound) {
				t.Fatalf("unexpected legacy anchor: %v", err)
			}
			assertNoDecisionReplyRows(t, store, d.TaskID, d.ID)
			anchor, err := activity.routeMessageAnchor(ctx, d, task)
			if err != nil || anchor.Body != "原始留言" || anchor.TaskID != task.ID || anchor.RootID != task.RootID {
				t.Fatalf("anchor=%+v err=%v", anchor, err)
			}
			task.ID = "another-task"
			if _, err := activity.routeMessageAnchor(ctx, d, task); !errors.Is(err, ErrActivityNotFound) {
				t.Fatalf("foreign anchor: %v", err)
			}
		})
	}
}

// M1 的退役形态：结算回合里「总结 + 追加进度」两条 say，卡片只认总结 ——
// 进度汇报不碰 result_summary，也不落第二份历史。两条正文都保留在决策动作
// 与 Router 会话转录里（审计与回看要原文），task_activities 不再复制它们。
//
// 顺序有意写成「总结在前、进度在后」：总结**之前**的进度汇报同样不写卡片，
// 但也不会被隐藏（既有契约 TestExplicitSettleSummaryWinsOverLastSay 钉住
// 决策动作里的原话顺序）。
func TestTurnSettledProgressAfterSummaryKeepsCardOnSummary(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t,
		"task-progress-dup", "run-progress-dup", "decision-progress-dup")
	decision.TriggerKind = RouterTriggerTurnSettled
	decision.TriggerRef = "turn-progress-dup"
	progressBody := "再补一句：三处改动都在 router 侧。"
	summaryBody := "结论：本轮改了三处，测试全绿。"
	decision.Actions = []RouterAction{
		{Seq: 0, Kind: RouterActionSay, Purpose: "summary", Body: summaryBody},
		{Seq: 1, Kind: RouterActionSay, Purpose: "progress", Body: progressBody},
	}
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}

	task, err := store.GetTask(ctx, "task-progress-dup")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.ResultSummary != summaryBody {
		t.Fatalf("result_summary = %q, want %q（追加进度不能碰卡片）", task.ResultSummary, summaryBody)
	}

	// 两条正文都留在决策动作里，顺序不变；不再落活动行。
	decisionRow, err := NewRouterStore(store.db).DecisionByTurn(ctx, "task-progress-dup", decision.TurnID)
	if err != nil || decisionRow == nil {
		t.Fatalf("decision for turn %s not recorded (%v)", decision.TurnID, err)
	}
	if len(decisionRow.Actions) != 2 ||
		decisionRow.Actions[0].Body != summaryBody || decisionRow.Actions[0].Purpose != "summary" ||
		decisionRow.Actions[1].Body != progressBody || decisionRow.Actions[1].Purpose != "progress" {
		t.Fatalf("settle decision says = %+v, want summary then progress", decisionRow.Actions)
	}
	assertNoDecisionReplyRows(t, store, "task-progress-dup", decision.ID)
}

// 没有总结的结算回合不能被误伤：进度汇报只留在转录里，卡片保持空 ——
// 会话每轮结算，拿进度顶掉卡片结论会把普通汇报升成任务结论。
func TestTurnSettledProgressWithoutSummaryKeepsCardEmpty(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t,
		"task-progress-keep", "run-progress-keep", "decision-progress-keep")
	decision.TriggerKind = RouterTriggerTurnSettled
	decision.TriggerRef = "turn-progress-keep"
	body := "正在跑测试，跑完再给结论。"
	decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Purpose: "progress", Body: body}}
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}

	task, err := store.GetTask(ctx, "task-progress-keep")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.ResultSummary != "" {
		t.Fatalf("没有总结的回合写了 result_summary: %q", task.ResultSummary)
	}
	decisionRow, err := NewRouterStore(store.db).DecisionByTurn(ctx, "task-progress-keep", decision.TurnID)
	if err != nil || decisionRow == nil {
		t.Fatalf("decision for turn %s not recorded (%v)", decision.TurnID, err)
	}
	if len(decisionRow.Actions) != 1 || decisionRow.Actions[0].Body != body || decisionRow.Actions[0].Purpose != "progress" {
		t.Fatalf("settle decision says = %+v, want the progress say", decisionRow.Actions)
	}
	assertNoDecisionReplyRows(t, store, "task-progress-keep", decision.ID)
}
