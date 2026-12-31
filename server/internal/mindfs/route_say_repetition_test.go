package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// S4：结算回合的总结只有「实质变化」才覆盖卡片。线上 #104 是用户问题的答案被
// 下一条失败通知顶掉；判据全部机械可判 —— 这一轮没跑过工具、系统发起（没有新
// 的用户留言）、没有作答提问卡，且新总结与卡片上那条字面高度相似 —— 此时降级
// 成 progress，卡片保持上一条实质结论。
//
// task_activities 退役后（计划 §7.4），say 的正文只存在决策动作与 Router 会话
// 转录里；这一层能观察到的就是卡片本身：降级时保持旧值，该写时写入新值。
func TestTurnSettledRepeatedSummaryDoesNotOverwriteCard(t *testing.T) {
	ctx := context.Background()
	oldSummary := "结论：三处修复已落地，等用户重启后复验。没做：线上端到端。下一步：重启。"
	newSummary := "结论：三处修复已落地，等用户重启后再复验。没做：线上端到端验证。下一步：重启。"

	cases := []struct {
		name     string
		toolCall bool
		payload  map[string]any
		wantCard string
	}{
		{
			// out_of_band=false 才是「系统发起、用户没说话」：只有这种回合才可能没带来
			// 新结论却把同一段话再写一遍。
			name:     "零工具的系统回合重复总结降级成 progress",
			payload:  map[string]any{"out_of_band": false, "answered_question": false},
			wantCard: oldSummary,
		},
		{
			name:     "跑过工具的回合照常写卡片",
			toolCall: true,
			payload:  map[string]any{"out_of_band": false, "answered_question": false},
			wantCard: newSummary,
		},
		{
			// out_of_band=true 是用户在会话视图里自己推了一轮 —— 这是新的用户发言，
			// 这一轮写下的结论必须落到卡片上。
			name:     "用户刚说过话的回合照常写卡片",
			payload:  map[string]any{"out_of_band": true, "answered_question": false},
			wantCard: newSummary,
		},
		{
			name:     "答复了提问卡的回合照常写卡片",
			payload:  map[string]any{"out_of_band": true, "answered_question": true},
			wantCard: newSummary,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, activity, decision, _ := answerDecisionFixture(t,
				"task-s4-"+strings.ReplaceAll(tc.name, " ", "-"), "run-s4", "decision-s4")
			taskID := decision.TaskID
			if err := store.UpdateTaskResultSummary(ctx, taskID, oldSummary); err != nil {
				t.Fatalf("seed result summary: %v", err)
			}
			decision.TriggerKind = RouterTriggerTurnSettled
			decision.TriggerRef = "turn-s4"
			decision.PlaceholderActivityID = ""
			decision.HadToolCalls = tc.toolCall
			decision.BriefJSON = turnSettledBriefJSON(t, tc.payload)
			decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Purpose: "summary", Body: newSummary}}
			if err := activity.ApplyRouteActions(ctx, decision); err != nil {
				t.Fatalf("ApplyRouteActions: %v", err)
			}
			task, err := store.GetTask(ctx, taskID)
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			if task.ResultSummary != tc.wantCard {
				t.Fatalf("result_summary = %q, want %q", task.ResultSummary, tc.wantCard)
			}
			assertNoDecisionReplyRows(t, store, taskID, decision.ID)
		})
	}
}

// 与卡片上那条毫不相干的总结照常写：判据是「实质变化」，不是「零工具就降级」。
func TestTurnSettledDifferentSummaryStillWritesCard(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t, "task-s4-diff", "run-s4-diff", "decision-s4-diff")
	if err := store.UpdateTaskResultSummary(ctx, decision.TaskID, "结论：接口改完了。下一步：联调。"); err != nil {
		t.Fatalf("seed result summary: %v", err)
	}
	body := "结论：单元测试 12 条全绿，tsc 干净。证据：go test ./server/... 全绿。没做：真机验收。"
	decision.TriggerKind = RouterTriggerTurnSettled
	decision.TriggerRef = "turn-s4-diff"
	decision.PlaceholderActivityID = ""
	decision.BriefJSON = turnSettledBriefJSON(t, map[string]any{"out_of_band": false, "answered_question": false})
	decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Purpose: "summary", Body: body}}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	task, err := store.GetTask(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.ResultSummary != body {
		t.Fatalf("result_summary = %q, want the new summary", task.ResultSummary)
	}
	assertNoDecisionReplyRows(t, store, decision.TaskID, decision.ID)
}

// S5 的退役形态：巡检零变化时 Router 仍会在会话里说一句「无变化」，但那只是
// 转录里的一段话 —— task_activities 不再落第二份历史，巡检回合也碰不到卡片。
// 重复与否发生在转录层，这一层没有副作用可判。
func TestInspectionSayWritesNoTaskSideEffects(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t, "task-s5", "run-s5", "decision-s5-a")
	body := "巡检：任务仍在运行，没有新的节点产出，暂无需要你处理的项。"
	decision.TriggerKind = RouterTriggerTaskOrphaned
	decision.TriggerRef = "turn-s5-a"
	decision.PlaceholderActivityID = ""
	decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Body: body}}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("first ApplyRouteActions: %v", err)
	}

	second := *decision
	second.ID = "decision-s5-b"
	second.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Body: body}}
	if err := activity.ApplyRouteActions(ctx, &second); err != nil {
		t.Fatalf("second ApplyRouteActions: %v", err)
	}

	assertNoDecisionReplyRows(t, store, decision.TaskID, decision.ID)
	assertNoDecisionReplyRows(t, store, decision.TaskID, second.ID)
	task, err := store.GetTask(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.TrimSpace(task.ResultSummary) != "" {
		t.Fatalf("result_summary = %q, want empty（巡检回合不写卡片结论）", task.ResultSummary)
	}
}

// 去重口径保留为纯函数的回归（登记簿本身仍在装配线上）：同一任务 + 同一触发类 +
// 同一任务状态，正文归一化后相同才算重复；30 分钟窗口过后重新算一次。
func TestInspectionDedupeFingerprintAndWindow(t *testing.T) {
	now := time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	d := newInspectionDedupe()
	d.now = func() time.Time { return now }
	body := "巡检：任务仍在运行。 没有新的产出。"

	if got := d.Repeated("task-1", "task_orphaned", StatusRunning, body); got {
		t.Fatalf("first report must not be treated as duplicate")
	}
	if got := d.Repeated("task-1", "task_orphaned", StatusRunning, "巡检：任务仍在运行。没有新的产出。"); !got {
		t.Fatalf("whitespace-only difference must be deduped")
	}
	if got := d.Repeated("task-1", "task_orphaned", StatusRunning, "巡检，任务仍在运行；没有新的产出！"); !got {
		t.Fatalf("punctuation-only difference must be deduped")
	}
	if got := d.Repeated("task-1", "task_orphaned", StatusPending, body); got {
		t.Fatalf("status change must not be deduped")
	}
	if got := d.Repeated("task-1", "turn_stalled", StatusRunning, body); got {
		t.Fatalf("trigger change must not be deduped")
	}
	if got := d.Repeated("task-1", "task_orphaned", StatusRunning, "巡检：任务已进入等待，节点在两分钟前停住。"); got {
		t.Fatalf("different body must not be deduped")
	}
	now = now.Add(inspectionDedupeWindow + time.Minute)
	if got := d.Repeated("task-1", "task_orphaned", StatusRunning, body); got {
		t.Fatalf("report must become visible again after the window")
	}
}

// RepeatedReport 的键里没有触发类型：同一段进度换个触发来源重复出现，
// 仍然只是同一句汇报。窗口内第二条（含标点差异）必须判重，窗口后重新算一次。
func TestRepeatedReportIgnoresTriggerKind(t *testing.T) {
	d := newInspectionDedupe()
	now := time.Now().UTC()
	d.now = func() time.Time { return now }
	body := "进度：节点仍在执行，暂无新结论。"
	if got := d.RepeatedReport("task-cross-trigger", body); got {
		t.Fatalf("first report must be visible")
	}
	now = now.Add(time.Minute)
	if got := d.RepeatedReport("task-cross-trigger", "进度，节点仍在执行！暂无新结论。"); !got {
		t.Fatalf("same report with only punctuation differences must be deduped regardless of trigger")
	}
	if got := d.RepeatedReport("task-other", body); got {
		t.Fatalf("different task must not be deduped")
	}
	now = now.Add(inspectionDedupeWindow + time.Minute)
	if got := d.RepeatedReport("task-cross-trigger", body); got {
		t.Fatalf("report must become visible again after the window")
	}
}

// S5 的另一半：巡检零变化时模型该沉默。应用层必须放行巡检回合的
// `router_stay_silent`，且沉默不产生任何副作用 —— 既不落活动行也不碰卡片。
func TestInspectionSilentTurnIsAccepted(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t, "task-s5-silent", "run-s5-silent", "decision-s5-silent")
	decision.TriggerKind = RouterTriggerTaskOrphaned
	decision.TriggerRef = "turn-s5-silent"
	decision.PlaceholderActivityID = ""
	decision.UserActivityID = ""
	decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSilent, Reason: "任务仍在运行，与上一次巡检没有变化"}}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("silent inspection turn must not be rejected: %v", err)
	}
	assertNoDecisionReplyRows(t, store, decision.TaskID, decision.ID)
	task, err := store.GetTask(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.TrimSpace(task.ResultSummary) != "" {
		t.Fatalf("result_summary = %q, want empty（沉默回合不写卡片）", task.ResultSummary)
	}
}

// 触发类型不能成为副作用的通道：同一段进度从 turn_settled 换到 run_settled
// 再报一次，任务侧（卡片/状态）同样纹丝不动 —— 汇报只是转录里的一段话。
func TestRepeatedProgressAcrossTriggersHasNoTaskSideEffects(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t,
		"task-progress-repeat", "run-progress-repeat", "decision-progress-a")
	body := "进度：Agent 仍在执行，没有新的产物。"
	decision.TriggerKind = RouterTriggerTurnSettled
	decision.TriggerRef = "turn-progress-a"
	decision.PlaceholderActivityID = ""
	decision.UserActivityID = ""
	decision.BriefJSON = turnSettledBriefJSON(t, map[string]any{"outcome": "out_of_band"})
	decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Purpose: "progress", Body: body}}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("first progress: %v", err)
	}

	second := *decision
	second.ID = "decision-progress-b"
	second.TriggerKind = RouterTriggerRunSettled
	second.TriggerRef = "run-progress-repeat"
	second.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Purpose: "progress", Body: body}}
	if err := NewRouterStore(store.db).InsertDecision(ctx, &second); err != nil {
		t.Fatalf("insert second decision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, &second); err != nil {
		t.Fatalf("second progress: %v", err)
	}

	assertNoDecisionReplyRows(t, store, decision.TaskID, decision.ID)
	assertNoDecisionReplyRows(t, store, decision.TaskID, second.ID)
	task, err := store.GetTask(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.TrimSpace(task.ResultSummary) != "" {
		t.Fatalf("result_summary = %q, want empty（progress 汇报不写卡片）", task.ResultSummary)
	}
}

// A：显式 summary 即使与刚汇报过的 progress 正文完全相同，也必须写回卡片 ——
// 收口结论不能被「刚才说过」吞掉。
func TestSameTextExplicitSummaryStillWritesCard(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t,
		"task-summary-same-text", "run-summary-same-text", "decision-summary-a")
	body := "结论：登录页已实现并通过审查。"
	decision.TriggerKind = RouterTriggerTurnSettled
	decision.TriggerRef = "turn-summary-a"
	decision.PlaceholderActivityID = ""
	decision.UserActivityID = ""
	decision.BriefJSON = turnSettledBriefJSON(t, map[string]any{"outcome": "out_of_band"})
	decision.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Body: body}}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("first progress: %v", err)
	}

	summary := *decision
	summary.ID = "decision-summary-b"
	summary.Actions = []RouterAction{{Seq: 0, Kind: RouterActionSay, Purpose: "summary", Body: body}}
	if err := NewRouterStore(store.db).InsertDecision(ctx, &summary); err != nil {
		t.Fatalf("insert summary decision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, &summary); err != nil {
		t.Fatalf("explicit summary: %v", err)
	}

	assertNoDecisionReplyRows(t, store, decision.TaskID, summary.ID)
	task, err := store.GetTask(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.TrimSpace(task.ResultSummary) != body {
		t.Fatalf("result_summary = %q, want %q", task.ResultSummary, body)
	}
}

// turnSettledBriefJSON 拼一份最小 brief：S4 的判据从 event.payload 里读
// out_of_band / answered_question。
func turnSettledBriefJSON(t *testing.T, payload map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"version": 1,
		"trigger": map[string]any{"kind": string(RouterTriggerTurnSettled)},
		"event":   map[string]any{"kind": string(RouterEventTurnSettled), "payload": payload},
	})
	if err != nil {
		t.Fatalf("marshal brief: %v", err)
	}
	return string(raw)
}

// assertNoDecisionReplyRows 断言该决策没有落下任何回复/占位活动行。
// task_activities 退役后，say 的真值是决策动作与 Router 会话转录；这条断言
// 钉住「应用决策不产生第二份历史」。
func assertNoDecisionReplyRows(t *testing.T, store *TaskStore, taskID, decisionID string) {
	t.Helper()
	all, err := NewActivityStore(store.db).ListIncludingHidden(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	for _, act := range all {
		if act.RouterDecisionID == decisionID {
			t.Fatalf("decision %s wrote activity row %s (body=%q status=%q), want none",
				decisionID, act.ID, act.Body, act.Status)
		}
	}
}
