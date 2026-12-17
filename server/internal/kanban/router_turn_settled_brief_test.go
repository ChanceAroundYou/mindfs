package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// H2：失败回合的结算事件必须自带失败标记与原因。
//
// `has_output` 对失败回合也成立（错误说明本身就是输出），Router 拿到的旧载荷
// 与正常回合完全一样，于是把故障当成了「这一轮正常结束」。
func TestTurnSettledPayloadCarriesFailure(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-failed-payload", "sess-main")
	reason := strings.Repeat("远端在中途断开了这条 SSE 流。", 30) // 远超过上限，验证会截断
	inserted, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		SessionKey: "sess-main",
		TurnID:     "turn-failed-payload",
		Excerpt:    "Prompt is too long",
		Failed:     true,
		Error:      reason,
	})
	if err != nil || !inserted {
		t.Fatalf("SettleSessionTurn: inserted=%v err=%v", inserted, err)
	}
	events := f.events(t, RouterEventTurnSettled)
	if len(events) != 1 {
		t.Fatalf("turn_settled events = %d, want 1", len(events))
	}
	var payload struct {
		Failed *bool  `json:"failed"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal([]byte(events[0].PayloadJSON), &payload); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	if payload.Failed == nil || !*payload.Failed {
		t.Fatalf("failed flag missing: %s", events[0].PayloadJSON)
	}
	if !strings.Contains(payload.Error, "远端在中途断开") {
		t.Fatalf("error text missing: %q", payload.Error)
	}
	if n := len([]rune(payload.Error)); n > turnSettledErrorRunes+1 {
		t.Fatalf("error keeps %d runes, want <= %d", n, turnSettledErrorRunes+1)
	}
	// brief 白名单要放行 failed，否则 Router 看到的是「载荷被截断」。
	brief := &SituationBrief{}
	event := events[0]
	if err := attachRouterEventBrief(ctx, f.store, brief, event); err != nil {
		t.Fatalf("attachRouterEventBrief: %v", err)
	}
	if got, _ := brief.Event.Payload["failed"].(bool); !got {
		t.Fatalf("brief dropped the failed flag: %#v", brief.Event.Payload)
	}
	if brief.Event.Truncated {
		t.Fatal("failed flag was treated as an unknown payload key")
	}
}

// brief 要把这一轮的产出摘要交给 Router，同时不能给它一条「run 不存在」的
// 假未验证项 —— 会话回合本来就没有 Run。
func TestTurnSettledBriefCarriesExcerptWithoutRunNoise(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-brief", "sess-main")
	excerpt := strings.Repeat("这一轮把会话列表的排序改成了按更新时间。", 40)
	payload := `{"session_key":"sess-main","turn_id":"turn-b","duration_ms":42000,` +
		`"has_output":true,"out_of_band":false,"answered_question":false,"excerpt":` + quoteJSON(excerpt) + `}`
	event := RouterEvent{
		ID: "revt-turn-b", TaskID: f.taskID, RootID: f.rootID, Kind: RouterEventTurnSettled,
		UniqueKey: "turn-b", UserActivityID: f.userID, PayloadJSON: payload,
	}
	brief := &SituationBrief{}
	if err := attachRouterEventBrief(ctx, f.store, brief, event); err != nil {
		t.Fatalf("attachRouterEventBrief: %v", err)
	}
	if brief.Evidence == nil {
		t.Fatal("no evidence block")
	}
	if brief.Event.Excerpt == "" {
		t.Fatal("brief lost the turn excerpt")
	}
	if n := len([]rune(brief.Event.Excerpt)); n > routerEventBriefExcerptRunes {
		t.Fatalf("excerpt keeps %d runes, want <= %d", n, routerEventBriefExcerptRunes)
	}
	if brief.Evidence.RunStatus == "missing" {
		t.Fatal("turn settlement was reported as a missing run")
	}
	for _, item := range brief.Evidence.Unverified {
		if strings.Contains(item, "run") && strings.Contains(item, "not found") {
			t.Fatalf("misleading unverified item: %q", item)
		}
	}
	if got := routerEventPayloadValue(brief.Event.Payload, "duration_ms"); got == nil {
		t.Fatal("turn payload keys were dropped from the brief")
	}
}

// 待决策项常常不在这一轮的最后一句：旧上限 400 字符只保留末尾 400 字，
// 一旦后面还有收尾说明，四条「待拍板」就被切掉，Router 只能看到结论（#68）。
func TestTurnSettledExcerptCarriesDecisionItemsBeyondLegacyLimit(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-excerpt", "sess-main")
	decision := "【待拍板】1) 是否上线 2) 换哪个模型 3) 摘要口径"
	// 决策项之后还有 600 个字符的收尾说明：落在旧 400 字窗口之外、新窗口之内。
	excerpt := strings.Repeat("过程记录。", 150) + decision + strings.Repeat("收尾说明。", 120)
	in := TurnSettledInput{SessionKey: "sess-main", TurnID: "turn-excerpt", Excerpt: excerpt}
	if _, err := f.svc.SettleSessionTurn(ctx, f.rootID, in); err != nil {
		t.Fatalf("SettleSessionTurn: %v", err)
	}
	events := f.events(t, RouterEventTurnSettled)
	if len(events) != 1 {
		t.Fatalf("turn_settled events = %d, want 1", len(events))
	}
	brief := &SituationBrief{}
	if err := attachRouterEventBrief(ctx, f.store, brief, events[0]); err != nil {
		t.Fatalf("attachRouterEventBrief: %v", err)
	}
	if !strings.Contains(brief.Event.Excerpt, "【待拍板】") {
		t.Fatalf("brief 丢失了待决策项（保留 %d 字）：\n%s",
			len([]rune(brief.Event.Excerpt)), brief.Event.Excerpt)
	}
	if n := len([]rune(brief.Event.Excerpt)); n > routerEventBriefExcerptRunes {
		t.Fatalf("excerpt keeps %d runes, want <= %d", n, routerEventBriefExcerptRunes)
	}
}

// 结算回合的动作不再走白名单（2026-12-17 裁决移除运行期放行表）：汇报、提问、
// 静默、通知照常，交出新执行也不再按回合类型被拒；保留的是执行类动作的
// 任务状态 / 在跑执行 / 过期 run 护栏。
func TestTurnSettledKeepsExecutionGuardsAfterWhitelistRemoval(t *testing.T) {
	brief := &SituationBrief{Event: &RouterBriefEvent{Kind: string(RouterEventTurnSettled)}}
	allowed := []RouterAction{
		{Seq: 0, Kind: RouterActionSay, Purpose: "summary", Body: "本轮改完了三处。"},
		{Seq: 1, Kind: RouterActionNotifyUser, Body: "会话已停在一个失败上。"},
		{Seq: 2, Kind: RouterActionSilent},
	}
	if err := validateRuntimeEventActions(brief, allowed, RouterConfig{}); err != nil {
		t.Fatalf("settlement actions rejected: %v", err)
	}
	handoff := []RouterAction{{Seq: 0, Kind: RouterActionRunWorkflow}}
	if err := validateRuntimeEventActions(brief, handoff, RouterConfig{}); err != nil {
		t.Fatalf("run_workflow should no longer be whitelist-rejected on a settlement turn: %v", err)
	}
	paused := &SituationBrief{Event: &RouterBriefEvent{Kind: string(RouterEventTurnSettled)}, Task: RouterBriefTask{Status: StatusPaused}}
	if err := validateRuntimeEventActions(paused, handoff, RouterConfig{}); err == nil {
		t.Fatal("run_workflow accepted on a paused task")
	}
	active := &SituationBrief{
		Event:           &RouterBriefEvent{Kind: string(RouterEventTurnSettled)},
		ActiveExecution: &RouterBriefExecution{Kind: "workflow", RunID: "run-1", Status: StatusRunning},
	}
	if err := validateRuntimeEventActions(active, handoff, RouterConfig{}); err == nil {
		t.Fatal("run_workflow accepted while an execution is active")
	}
	stale := &SituationBrief{
		Event:     &RouterBriefEvent{Kind: string(RouterEventTurnSettled)},
		Trigger:   RouterBriefTrigger{Kind: RouterTriggerRunSettled, Ref: "run-9"},
		LatestRun: &RouterBriefRun{ID: "run-8"},
	}
	if err := validateRuntimeEventActions(stale, handoff, RouterConfig{}); err == nil {
		t.Fatal("run_workflow accepted for a stale run event")
	}
}
func quoteJSON(text string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// routerEventPayloadValue 读 brief 里 payload 的某个键（只用于断言）。
func routerEventPayloadValue(payload map[string]any, key string) any {
	if payload == nil {
		return nil
	}
	return payload[key]
}

// 事件必须映射成一个 Router 认识的触发类型，否则 coordinate 会把它当未知 kind
// 直接 skipped，事件写得再准也没人处理。
func TestTurnSettledEventMapsToSettlementTrigger(t *testing.T) {
	event := RouterEvent{
		ID: "revt-map", TaskID: "task-map", RootID: "root", Kind: RouterEventTurnSettled,
		TurnID: "turn-map", UserActivityID: "act-map",
	}
	trigger, kind := routerTriggerForEvent(event)
	if kind != RouterTriggerTurnSettled {
		t.Fatalf("trigger kind = %q, want %q", kind, RouterTriggerTurnSettled)
	}
	if trigger.TriggerRef != "turn-map" {
		t.Fatalf("trigger ref = %q, want the turn id", trigger.TriggerRef)
	}
	if trigger.Event == nil || trigger.Event.Kind != RouterEventTurnSettled {
		t.Fatal("trigger lost the event body")
	}
}
