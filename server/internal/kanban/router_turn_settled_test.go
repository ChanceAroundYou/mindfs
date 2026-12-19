package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// W2：任务会话的回合结算事件。
//
// 问题：Router 只在「Run 结算 / 事件」时被唤醒。用户在任务详情里直接推进一次
// 会话（追问、委派、改口），那一轮结束没有任何事件，Router 既不总结也不跟进度
// （线上 #68 就是这样漂走的）。EndSessionTurn 是所有会话回合的唯一终结器，
// 由它发一条 turn_settled，Router 才有收拾这一轮的机会。

type turnSettledFixture struct {
	svc    *Service
	store  *TaskStore
	rootID string
	taskID string
	userID string
}

func newTurnSettledFixture(t *testing.T, taskID, mainSession string) *turnSettledFixture {
	t.Helper()
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	if _, err := store.CreateTask(ctx,
		Task{ID: taskID, RootID: root.ID, Name: "会话跟进", Status: StatusWaitingUser, MainSessionKey: mainSession},
		TaskEvent{ID: taskID + "-created", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	userID := taskID + "-user"
	user := &TaskActivity{
		ID: userID, TaskID: taskID, RootID: root.ID, Type: ActivityTypeUserMessage,
		Role: RoleUser, Body: "把 #68 那条会话的进度也跟上", Status: ActivityStatusCompleted,
		CreatedAt: time.Now().UTC().Add(-3 * time.Minute),
	}
	if err := NewActivityStore(store.db).Insert(ctx, user); err != nil {
		t.Fatalf("insert user activity: %v", err)
	}
	return &turnSettledFixture{svc: svc, store: store, rootID: root.ID, taskID: taskID, userID: userID}
}

func (f *turnSettledFixture) events(t *testing.T, kind RouterEventKind) []RouterEvent {
	t.Helper()
	events, err := NewRouterStore(f.store.db).ListEventsByTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	var out []RouterEvent
	for _, ev := range events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// 同一回合只产一条事件：EndSessionTurn 可能被重连、重放、重复调度命中多次。
func TestSettleSessionTurnEmitsOneEventPerTurn(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-once", "sess-main")
	in := TurnSettledInput{
		SessionKey: "sess-main",
		TurnID:     "turn-a",
		Excerpt:    "把会话列表的排序改成了按更新时间。",
		ToolCalls:  2,
	}
	inserted, err := f.svc.SettleSessionTurn(ctx, f.rootID, in)
	if err != nil {
		t.Fatalf("SettleSessionTurn: %v", err)
	}
	if !inserted {
		t.Fatal("first turn settlement did not insert an event")
	}
	inserted, err = f.svc.SettleSessionTurn(ctx, f.rootID, in)
	if err != nil {
		t.Fatalf("SettleSessionTurn (replay): %v", err)
	}
	if inserted {
		t.Fatal("replaying the same turn id inserted a second event")
	}
	events := f.events(t, RouterEventTurnSettled)
	if len(events) != 1 {
		t.Fatalf("turn_settled events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.UserActivityID != f.userID {
		t.Fatalf("event user activity = %q, want %q", ev.UserActivityID, f.userID)
	}
	if ev.TurnID == "" {
		t.Fatal("event has no deterministic turn id")
	}
	if ev.StepKind != RouterStepKindReply || ev.StepID != "turn-a" {
		t.Fatalf("reply Step = kind %q id %q, want reply/turn-a", ev.StepKind, ev.StepID)
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Steps) != 1 || projection.Steps[0].Kind != RouterStepKindReply {
		t.Fatalf("reply projection = %+v, want one Reply Step", projection.Steps)
	}
	if got := routerEventPayloadString(ev.PayloadJSON, "excerpt"); !strings.Contains(got, "会话列表") {
		t.Fatalf("event excerpt = %q", got)
	}
	// tool_calls 是 Router 判断「这一轮有没有真干活」的唯一依据（turn_settled
	// 回合的最后一条 say 要靠它才允许升成任务结论），必须在载荷里。
	if got := routerEventPayloadInt(ev.PayloadJSON, "tool_calls"); got != 2 {
		t.Fatalf("event tool_calls = %d, want 2", got)
	}
}

// 不是任务绑定的会话（普通聊天会话）不该产生任何任务事件。
func TestSettleSessionTurnSkipsNonTaskSession(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-other", "sess-main")
	inserted, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		SessionKey: "sess-unrelated", TurnID: "turn-x", Excerpt: "随便聊了两句。",
	})
	if err != nil {
		t.Fatalf("SettleSessionTurn: %v", err)
	}
	if inserted {
		t.Fatal("non-task session produced a task event")
	}
	if events := f.events(t, RouterEventTurnSettled); len(events) != 0 {
		t.Fatalf("turn_settled events = %d, want 0", len(events))
	}
}

// 任务绑定的会话不止主会话：节点会话、委派会话同样要能反查到任务。
func TestTaskIDForSessionFindsEveryBinding(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-bind", "sess-main")
	if got, err := f.store.TaskIDForSession(ctx, "sess-main"); err != nil || got != f.taskID {
		t.Fatalf("TaskIDForSession(main) = %q, %v", got, err)
	}
	act := &TaskActivity{
		ID: "act-node-session", TaskID: f.taskID, RootID: f.rootID, Type: ActivityTypeAgentReply,
		Role: RoleAgent, Body: "节点里干了一段活", Status: ActivityStatusCompleted,
		SessionKey: "sess-node", CreatedAt: time.Now().UTC(),
	}
	if err := NewActivityStore(f.store.db).Insert(ctx, act); err != nil {
		t.Fatalf("insert node activity: %v", err)
	}
	if got, err := f.store.TaskIDForSession(ctx, "sess-node"); err != nil || got != f.taskID {
		t.Fatalf("TaskIDForSession(node activity) = %q, %v", got, err)
	}
	if got, err := f.store.TaskIDForSession(ctx, "sess-nowhere"); err != nil || got != "" {
		t.Fatalf("TaskIDForSession(unknown) = %q, %v", got, err)
	}
}

// 结算回合不计入用户留言的 3 回合预算：否则用户问一句、会话答一轮，
// Router 就被自己的收尾动作挤掉了预算。
func TestTurnSettledExcludedFromUserTurnBudget(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-budget", "sess-main")
	decisions := NewRouterStore(f.store.db)
	for i, turn := range []string{"turn-1", "turn-2", "turn-3"} {
		if err := decisions.InsertDecision(ctx, &RouterDecision{
			ID:             "dec-" + turn,
			TaskID:         f.taskID,
			RootID:         f.rootID,
			TurnID:         turn,
			UserActivityID: f.userID,
			TriggerKind:    RouterTriggerTurnSettled,
			Status:         RouterDecisionApplied,
			CreatedAt:      time.Now().UTC().Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("InsertDecision(%s): %v", turn, err)
		}
	}
	used, err := countUserTurnDecisions(ctx, f.store.db, f.taskID, f.userID)
	if err != nil {
		t.Fatalf("countUserTurnDecisions: %v", err)
	}
	if used != 0 {
		t.Fatalf("turns used = %d, want 0 (settlement turns must not consume the user budget)", used)
	}
}

// 结算回合自己也要有上限：每个任务每小时最多 20 次，超了要能说出原因。
func TestSettlementTurnBudgetCapsPerHour(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-cap", "sess-main")
	now := time.Now().UTC()
	decisions := NewRouterStore(f.store.db)
	for i := 0; i < routerSettlementTurnsPerHour; i++ {
		turn := "turn-cap-" + string(rune('a'+i))
		if err := decisions.InsertDecision(ctx, &RouterDecision{
			ID:             "dec-" + turn,
			TaskID:         f.taskID,
			RootID:         f.rootID,
			TurnID:         turn,
			UserActivityID: f.userID,
			TriggerKind:    RouterTriggerTurnSettled,
			Status:         RouterDecisionApplied,
			CreatedAt:      now.Add(-time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("InsertDecision(%s): %v", turn, err)
		}
	}
	allowed, reason, err := settlementTurnBudget(ctx, f.store, f.taskID, now)
	if err != nil {
		t.Fatalf("settlementTurnBudget: %v", err)
	}
	if allowed {
		t.Fatal("budget allowed a 21st settlement turn in the same hour")
	}
	if !strings.Contains(reason, "20") {
		t.Fatalf("skip reason does not name the limit: %q", reason)
	}
	// 一小时以外的旧回合不占本次额度。
	allowed, _, err = settlementTurnBudget(ctx, f.store, f.taskID, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("settlementTurnBudget(+2h): %v", err)
	}
	if !allowed {
		t.Fatal("old settlement turns still consume the hourly budget")
	}
}

// 会话结算绑定着 Workflow Run 时，事件必须带上 Run 身份与节点证据：
// 「这一轮会话干完了」不等于「Workflow 成功了」。#112 里 Run 投影是
// plan=unknown / implement=cancelled，Router 却只看到完成正文。
func TestTurnSettledCarriesBoundRunEvidence(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-run-bound", "sess-main")
	run := &WorkflowRun{
		ID: "run-turn-bound", TaskID: f.taskID, Revision: 1,
		TriggeredBy: WorkflowTriggeredByUser,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{
			ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现"},
		}}},
	}
	if err := f.store.CreateWorkflowRunAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateWorkflowRunAndSetEngine: %v", err)
	}
	if _, err := f.store.SetWorkflowRunSessionKey(ctx, run.ID, "sess-main"); err != nil {
		t.Fatalf("SetWorkflowRunSessionKey: %v", err)
	}
	nr := startWorkflowAgentNode(t, f.store, run.ID, "build", "sess-main")
	if _, err := f.store.MarkWorkflowNodeRunUnknown(ctx, nr, "startup_ambiguous_side_effect"); err != nil {
		t.Fatalf("MarkWorkflowNodeRunUnknown: %v", err)
	}

	inserted, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		SessionKey: "sess-main", TurnID: "turn-run-bound", ToolCalls: 12,
		Excerpt: "本地已经改完并提交，但流程记录还没收尾。",
	})
	if err != nil || !inserted {
		t.Fatalf("SettleSessionTurn: inserted=%v err=%v", inserted, err)
	}
	events := f.events(t, RouterEventTurnSettled)
	if len(events) != 1 {
		t.Fatalf("turn_settled events = %d, want 1", len(events))
	}
	if events[0].RunID != run.ID {
		t.Fatalf("turn_settled RunID = %q, want %q", events[0].RunID, run.ID)
	}

	brief := &SituationBrief{}
	if err := attachRouterEventBrief(ctx, f.store, brief, events[0]); err != nil {
		t.Fatalf("attachRouterEventBrief: %v", err)
	}
	if brief.Evidence == nil {
		t.Fatal("no evidence block")
	}
	if _, ok := evidenceNodesByID(brief)["build"]; !ok {
		t.Fatalf("brief 没有带上绑定 Run 的节点证据：%+v", brief.Evidence.Nodes)
	}
	found := false
	for _, item := range brief.Evidence.Unverified {
		if strings.Contains(item, "settled session turn") && strings.Contains(item, "does not prove") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("缺少「会话结算不等于 Workflow 成功」的未验证项：%+v", brief.Evidence.Unverified)
	}
}

// 用户留言的 3 回合额度用尽后，会话回合结算仍要能开：它花的是自己的每小时额度。
func TestSettlementTurnIgnoresExhaustedUserTurnBudget(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-turn-gate", "sess-main")
	decisions := NewRouterStore(f.store.db)
	for _, turn := range []string{"u1", "u2", "u3"} {
		if err := decisions.InsertDecision(ctx, &RouterDecision{
			ID: "dec-" + turn, TaskID: f.taskID, RootID: f.rootID, TurnID: turn,
			UserActivityID: f.userID, TriggerKind: RouterTriggerUserMessage,
			Status: RouterDecisionApplied, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("InsertDecision(%s): %v", turn, err)
		}
	}
	reason, err := eventTurnBudgetSkip(ctx, f.store, RouterEvent{
		Kind: RouterEventTurnSettled, TaskID: f.taskID,
	}, f.userID)
	if err != nil {
		t.Fatalf("eventTurnBudgetSkip: %v", err)
	}
	if reason != "" {
		t.Fatalf("settlement turn was skipped by the user budget: %q", reason)
	}
	// 对照：普通事件仍会被 3 回合额度挡住。
	reason, err = eventTurnBudgetSkip(ctx, f.store, RouterEvent{
		Kind: RouterEventRunFailed, TaskID: f.taskID,
	}, f.userID)
	if err != nil {
		t.Fatalf("eventTurnBudgetSkip(run_failed): %v", err)
	}
	if !strings.Contains(reason, "turn budget exhausted") {
		t.Fatalf("run_failed was not budget-limited: %q", reason)
	}
}

func TestSettlementBudgetDefersWithoutLosingEvent(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.addUserActivity(t, "origin")
	for i := 0; i < routerSettlementTurnsPerHour; i++ {
		turn := "cap-" + string(rune('a'+i))
		must(t, f.events.InsertDecision(ctx, &RouterDecision{ID: "dec-" + turn, TaskID: "task-1", RootID: f.root.ID, TurnID: turn, UserActivityID: "origin", TriggerKind: RouterTriggerTurnSettled, Status: RouterDecisionApplied, CreatedAt: time.Now().UTC()}), "seed budget")
	}
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, TurnID: "defer-me", UserActivityID: "origin"})
	decision := &RouterDecision{TaskID: ev.TaskID, TurnID: ev.TurnID}
	if f.router.beginCoordinateEventTurn(ctx, decision, &ev) {
		t.Fatal("budget bypassed")
	}
	got := f.eventByID(t, ev.TaskID, ev.ID)
	if got.Status != RouterEventPending || got.Attempt != ev.Attempt {
		t.Fatalf("deferred status=%s attempt=%d", got.Status, got.Attempt)
	}
	if ok, err := f.events.ClaimEvent(ctx, ev.ID, "early"); err != nil || ok {
		t.Fatalf("early claim=%v err=%v", ok, err)
	}
	pending, err := f.events.ListPendingEvents(ctx, 100)
	must(t, err, "list pending")
	for _, p := range pending {
		if p.ID == ev.ID {
			t.Fatal("deferred event still polled")
		}
	}
	_, err = f.store.db.Exec(`UPDATE router_decisions SET created_at=? WHERE task_id=?`, formatRouterTime(time.Now().Add(-2*time.Hour)), ev.TaskID)
	must(t, err, "expire budget")
	_, err = f.store.db.Exec(`UPDATE router_events SET updated_at=? WHERE id=?`, formatRouterTime(time.Now().Add(-2*time.Minute)), ev.ID)
	must(t, err, "advance clock")
	if !f.router.beginCoordinateEventTurn(ctx, decision, &ev) {
		t.Fatal("original event not resumed")
	}
}
