package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// W1 T2：监管预算两个窗口。用户裁定「每 Run 12 个、每小时 20 个」，用尽只通知
// 不取消。计数口径是一个决策里每个**有副作用的监管动作**计 1，say / ask_user 不计。

func TestSupervisionBudgetDefaultsPerRunAndHour(t *testing.T) {
	cfg := RouterConfig{}.Normalized().Supervision
	if cfg.MaxActionsPerRun != defaultSupervisionMaxActionsPerRun {
		t.Fatalf("default actions/run = %d, want %d", cfg.MaxActionsPerRun, defaultSupervisionMaxActionsPerRun)
	}
	if cfg.MaxActionsPerHour != defaultSupervisionMaxActionsPerHour {
		t.Fatalf("default actions/hour = %d, want %d", cfg.MaxActionsPerHour, defaultSupervisionMaxActionsPerHour)
	}
	if cfg.MaxActionsPerRun != 12 || cfg.MaxActionsPerHour != 20 {
		t.Fatalf("defaults = run %d / hour %d, want 12 / 20", cfg.MaxActionsPerRun, cfg.MaxActionsPerHour)
	}
}

// 行为（T2）：本 Run 的监管动作预算用尽后，下一个写动作不执行，但**不再**把任务
// 投影成 waiting_user、也**不再**写 attention/ask/请求批准。任务保持可内部管理的
// 状态（仍在 running），预算暂停这一事实落库，供重启恢复与重复耗尽去重。
// 预算用尽绝不自动取消任何节点，也不产生任何用户可见的「需要你」信号。
func TestSupervisionRunBudgetExhaustedPausesInternally(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeCoordinate,
		IdleClose: time.Hour,
		Supervision: RouterSupervisionConfig{
			Mode: RouterSupervisionOn, MaxActionsPerRun: 2, MaxActionsPerHour: 20,
		},
	})
	seedSupervisionActions(t, f, "run-1", RouterTriggerRunStalled, 2)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_notify_user",
		args: map[string]any{"body": "节点卡住了"},
	}}
	ev := f.runStalledEvent(t, "run-budget-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	got := f.waitEvent(t, ev.ID, RouterEventDone)
	if !strings.Contains(got.LastError, "supervision_budget_exhausted") {
		t.Fatalf("event reason = %q, want supervision_budget_exhausted", got.LastError)
	}
	if !strings.Contains(got.LastError, "this run") {
		t.Fatalf("event reason = %q, want it to name the per-run quota", got.LastError)
	}
	task := f.task(t, "task-1")
	if task.Status == StatusWaitingUser {
		t.Fatal("budget exhaustion must NOT project the task into waiting_user")
	}
	if task.Status != StatusRunning {
		t.Fatalf("task status = %q, want it left running (internally managed)", task.Status)
	}
	if isTerminalStatus(task.Status) {
		t.Fatal("budget exhaustion must not terminalize the task")
	}
	nr, err := f.store.WorkflowNodeRunByKey(context.Background(), "run-1", "agent-1", "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	if nr.Status != NodeRunRunning {
		t.Fatalf("node run status = %q; budget exhaustion must not cancel anything", nr.Status)
	}
	if hasVisibleSystemLine(t, f, "预算") || hasVisibleSystemLine(t, f, "监管") {
		t.Fatal("budget exhaustion must not write a user-visible attention line")
	}
	active, err := NewRouterStore(f.store.db).supervisionBudgetPauseActive(
		context.Background(), f.root.ID, supervisionBudgetPauseKey("task-1"))
	if err != nil {
		t.Fatalf("supervisionBudgetPauseActive: %v", err)
	}
	if !active {
		t.Fatal("budget pause fact was not persisted")
	}
}

// 行为（T2）：预算暂停必须跨重启恢复 —— 换一个 Service（共享同一库 = 进程重启）
// 仍能读到暂停事实，且重启前后都只表现为「内部暂停」：任务状态不变、没有 attention。
// 复查窗口未到前暂停记录保留；窗口过去后清掉，允许下一周期重新评估（不是永久停止门）。
func TestSupervisionRunBudgetExhaustedPauseSurvivesRestart(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeCoordinate,
		IdleClose: time.Hour,
		Supervision: RouterSupervisionConfig{
			Mode: RouterSupervisionOn, MaxActionsPerRun: 2, MaxActionsPerHour: 20,
		},
	})
	seedSupervisionActions(t, f, "run-1", RouterTriggerRunStalled, 2)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_notify_user",
		args: map[string]any{"body": "节点卡住了"},
	}}
	ev := f.runStalledEvent(t, "restart-budget-turn")
	ctx := context.Background()
	if _, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	rootID := f.root.ID
	pauseKey := supervisionBudgetPauseKey("task-1")

	// 重启：新 Service / 新连接共享同一个库。
	svc2 := NewService(testRoots{root: f.root})
	store2, err := svc2.taskStore(rootID)
	if err != nil {
		t.Fatalf("restart task store: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	restarted := NewRouterStore(store2.db)

	active, err := restarted.supervisionBudgetPauseActive(ctx, rootID, pauseKey)
	if err != nil {
		t.Fatalf("pause active after restart: %v", err)
	}
	if !active {
		t.Fatal("budget pause did not survive restart (state must not be memory-only)")
	}
	if task := f.task(t, "task-1"); task.Status != StatusRunning {
		t.Fatalf("task status after restart = %q, want running (internally managed, not user wait)", task.Status)
	}
	if hasVisibleSystemLine(t, f, "预算") || hasVisibleSystemLine(t, f, "监管") {
		t.Fatal("restart must not resurface a user-visible attention line")
	}

	// 复查窗口未到：记录保留。
	if cleared, err := restarted.recheckSupervisionBudgetPauses(ctx, rootID, time.Now().UTC()); err != nil || cleared != 0 {
		t.Fatalf("recheck before window: cleared=%d err=%v, want 0/nil", cleared, err)
	}
	if active, err := restarted.supervisionBudgetPauseActive(ctx, rootID, pauseKey); err != nil || !active {
		t.Fatalf("pause must remain before its window: active=%v err=%v", active, err)
	}
	// 复查窗口过后：清掉，不构成永久停止门。
	if cleared, err := restarted.recheckSupervisionBudgetPauses(ctx, rootID, time.Now().UTC().Add(2*time.Hour)); err != nil || cleared != 1 {
		t.Fatalf("recheck after window: cleared=%d err=%v, want 1/nil", cleared, err)
	}
	if active, err := restarted.supervisionBudgetPauseActive(ctx, rootID, pauseKey); err != nil || active {
		t.Fatalf("pause must clear after its window: active=%v err=%v", active, err)
	}
	// 清掉之后任务仍只是内部管理：用户侧没有任何新增。
	if task := f.task(t, "task-1"); task.Status != StatusRunning {
		t.Fatalf("task status after window = %q, want running", task.Status)
	}
	if hasVisibleSystemLine(t, f, "预算") {
		t.Fatal("clearing the pause must not write a user-visible line")
	}
}

// 行为（T2）：小时额度窗口恢复后，同一个写动作应在既有授权与幂等路径内重新可用，
// 不因为「曾经耗尽」就永久拒绝。这里把唯一一条历史监管动作放到窗口外，新动作应被应用。
func TestSupervisionHourlyBudgetRecoversAfterWindow(t *testing.T) {
	f := supervisionFixture(t, RouterSupervisionOn)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeCoordinate,
		IdleClose: time.Hour,
		Supervision: RouterSupervisionConfig{
			Mode: RouterSupervisionOn, MaxActionsPerRun: 20, MaxActionsPerHour: 1,
		},
	})
	// 唯一的历史动作已过期到小时窗口外：小时额度应恢复为可用。
	seedSupervisionActionsAt(t, f, "run-1", RouterTriggerRunFailed, 1, time.Now().UTC().Add(-2*time.Hour))
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_notify_user",
		args: map[string]any{"body": "窗口恢复后再提醒一次"},
	}}
	ev := f.runFailedEvent(t, "recover-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	got := f.waitEvent(t, ev.ID, RouterEventDone)
	if strings.Contains(got.LastError, "supervision_budget_exhausted") {
		t.Fatalf("hourly window recovered but the write action was still refused: %q", got.LastError)
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(context.Background(), "task-1", "recover-turn")
	must(t, err, "DecisionByTurn")
	if decision.Status != RouterDecisionApplied {
		t.Fatalf("decision status = %q, want applied after window recovery", decision.Status)
	}
}

// 行为：小时额度按**动作**计数，不按「决策回合」计数 —— 一个回合里两个副作用
// 动作要算两个。旧口径（每回合算 1）会让这里放过第三个动作。
func TestSupervisionHourlyBudgetCountsActionsNotTurns(t *testing.T) {
	f := supervisionFixture(t, RouterSupervisionOn)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeCoordinate,
		IdleClose: time.Hour,
		Supervision: RouterSupervisionConfig{
			Mode: RouterSupervisionOn, MaxActionsPerHour: 2,
		},
	})
	// 一个已应用的决策，里面两个 notify_user：小时额度应已用掉 2/2。
	seedSupervisionActions(t, f, "run-1", RouterTriggerRunFailed, 2)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_notify_user",
		args: map[string]any{"body": "再说明一次"},
	}}
	ev := f.runFailedEvent(t, "hour-budget-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	got := f.waitEvent(t, ev.ID, RouterEventDone)
	if !strings.Contains(got.LastError, "supervision_budget_exhausted") {
		t.Fatalf("event reason = %q, want supervision_budget_exhausted", got.LastError)
	}
	if !strings.Contains(got.LastError, "last hour") {
		t.Fatalf("event reason = %q, want it to name the hourly quota", got.LastError)
	}
}

// 行为：say / ask_user / silent 不是副作用动作，预算满了也照常可用。
func TestSupervisionBudgetIgnoresSayAndAsk(t *testing.T) {
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode:            RouterSupervisionOn,
		ActionsThisRun:  defaultSupervisionMaxActionsPerRun,
		ActionsLastHour: defaultSupervisionMaxActionsPerHour,
	}}
	cfg := RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}}
	talk := []RouterAction{
		{Kind: RouterActionSay, Body: "进展：仍在执行"},
		{Kind: RouterActionAskUser, Body: "要继续等吗？"},
	}
	if err := validateSupervisionActions(brief, talk, cfg); err != nil {
		t.Fatalf("say/ask must not be budgeted: %v", err)
	}
	// 正对照：同样的观测下补一个有副作用的动作就必须被拒。
	write := append(append([]RouterAction{}, talk...), RouterAction{Kind: RouterActionNotifyUser, Body: "再提醒一次"})
	if err := validateSupervisionActions(brief, write, cfg); err == nil {
		t.Fatal("notify_user past the exhausted budget must be refused")
	}
}

// 行为（T2）：低频只读核查（unknown 节点复查 + 预算暂停复查）不写 router_decisions，
// 因此不消耗写动作预算；核查跑多少拍都不会把后续写动作「预算掉」。
func TestSupervisionReadOnlyRecheckDoesNotConsumeActionBudget(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeCoordinate,
		IdleClose: time.Hour,
		Supervision: RouterSupervisionConfig{
			Mode: RouterSupervisionOn, MaxActionsPerRun: 2, MaxActionsPerHour: 2,
		},
	})
	ctx := context.Background()
	// 造一个 unknown 节点，让 unknown 复查真的记一次核查（而不是空转）。
	// nodeID 刻意不在 run.NodeStates 里，才会走「仍未解决 → 记核查」分支。
	f.addNodeRun(t, NodeRun{ID: "nr-unknown", RunID: "run-1", NodeID: "agent-x", Status: NodeRunUnknown,
		Attempt: 2, PrevAttemptID: "nr-1", Output: map[string]any{"worktree_error": "uncertain"}})
	for i := 0; i < 5; i++ {
		now := time.Now().UTC().Add(time.Duration(i) * time.Minute)
		if err := f.svc.recheckRecoveredWorkflowRuns(ctx, f.root.ID, now); err != nil {
			t.Fatalf("recheckRecoveredWorkflowRuns: %v", err)
		}
		if _, err := NewRouterStore(f.store.db).recheckSupervisionBudgetPauses(ctx, f.root.ID, now); err != nil {
			t.Fatalf("recheckSupervisionBudgetPauses: %v", err)
		}
	}
	if thisRun, lastHour := f.svc.supervisionActionUsage(ctx, f.store, "task-1", "run-1", time.Now().UTC()); thisRun != 0 || lastHour != 0 {
		t.Fatalf("read-only recheck consumed the write-action budget: run=%d hour=%d, want 0/0", thisRun, lastHour)
	}
	// 正对照：预算没被核查吃掉，一条真实写动作应被允许。
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_notify_user",
		args: map[string]any{"body": "仅核查不应吃掉预算"},
	}}
	ev := f.runStalledEvent(t, "readonly-turn")
	if _, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	got := f.waitEvent(t, ev.ID, RouterEventDone)
	if strings.Contains(got.LastError, "supervision_budget_exhausted") {
		t.Fatalf("write action was budget-refused after only read-only rechecks: %q", got.LastError)
	}
}

// 行为（T2）：写动作预算用尽只挡副作用动作；真实用户决定（ask_user）不是预算对象，
// 仍照常落地为问题卡片并停等，类型/绑定/审计不变。
func TestSupervisionBudgetExhaustedStillAllowsRealAskUser(t *testing.T) {
	f := supervisionFixture(t, RouterSupervisionOn)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeCoordinate,
		IdleClose: time.Hour,
		Supervision: RouterSupervisionConfig{
			Mode: RouterSupervisionOn, MaxActionsPerRun: 1, MaxActionsPerHour: 1,
		},
	})
	// 写动作额度已用尽。
	seedSupervisionActions(t, f, "run-1", RouterTriggerRunFailed, 1)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_ask_user",
		args: map[string]any{"question": "这个失败要我继续自动重试吗？"},
	}}
	ev := f.runFailedEvent(t, "ask-under-budget-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	got := f.waitEvent(t, ev.ID, RouterEventDone)
	if strings.Contains(got.LastError, "supervision_budget_exhausted") {
		t.Fatalf("ask_user must not be budgeted: %q", got.LastError)
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(context.Background(), "task-1", "ask-under-budget-turn")
	must(t, err, "DecisionByTurn")
	if decision.Status != RouterDecisionApplied {
		t.Fatalf("decision status = %q, want applied (real ask is not budgeted)", decision.Status)
	}
	acts, err := NewActivityStore(f.store.db).List(context.Background(), "task-1")
	must(t, err, "List activities")
	foundQuestion := false
	for _, act := range acts {
		if act.Type == ActivityTypeQuestion {
			foundQuestion = true
		}
	}
	if !foundQuestion {
		t.Fatalf("real ask_user did not land a question card: %+v", acts)
	}
}

// seedSupervisionActions 造一个已应用的决策，里面 n 个副作用动作 —— 刻意放在同
// 一个回合里，好让「按动作计数」与「按回合计数」两种口径给出不同的数字。
func seedSupervisionActions(t *testing.T, f *coordinateFixture, runID string, trigger RouterTriggerKind, n int) {
	t.Helper()
	seedSupervisionActionsAt(t, f, runID, trigger, n, time.Now().UTC().Add(-time.Minute))
}

func seedSupervisionActionsAt(t *testing.T, f *coordinateFixture, runID string, trigger RouterTriggerKind, n int, at time.Time) {
	t.Helper()
	actions := make([]RouterAction, 0, n)
	for i := 0; i < n; i++ {
		actions = append(actions, RouterAction{Kind: RouterActionNotifyUser, Body: "进展", Seq: i})
	}
	decision := &RouterDecision{
		ID:          "seed-" + runID,
		TaskID:      "task-1",
		RootID:      f.root.ID,
		TriggerKind: trigger,
		TriggerRef:  runID,
		TurnID:      "seed-turn-" + runID,
		Actions:     actions,
		Status:      RouterDecisionApplied,
		CreatedAt:   at.UTC(),
	}
	if err := NewRouterStore(f.store.db).InsertDecision(context.Background(), decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
}

func hasVisibleSystemLine(t *testing.T, f *coordinateFixture, needle string) bool {
	t.Helper()
	acts, err := NewActivityStore(f.store.db).List(context.Background(), "task-1")
	must(t, err, "List activities")
	for _, act := range acts {
		if act.Type == ActivityTypeAttention && strings.Contains(act.Body, needle) {
			return true
		}
	}
	return false
}
