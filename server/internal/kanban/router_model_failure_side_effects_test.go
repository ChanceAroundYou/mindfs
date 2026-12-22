package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// D10（S12 验收矩阵）：模型 429、超时与流中断是分类处理的瞬时/配额失败，
// 必须不误取消 Task、不回退 Worker，也不重复应用「结果未知」的副作用——
// 已记录但未应用的写入动作，要么恰好应用一次（留言路径 salvage），要么随失败
// 回合整体丢弃、由重试回合重新决定（事件路径），绝不出现第二次可见效果。

// recordThenInterruptAgent 模拟「模型已调用写入工具（已记录、未应用）之后流中断」：
// 第一次回合走真实工具链记录动作再返回中断错误，之后的回合交给内层脚本 agent
// （脚本里重发同一副作用），用于验证重试不重复应用。
type recordThenInterruptAgent struct {
	mu    sync.Mutex
	calls int
	tool  string
	args  map[string]any
	cause error
	inner *scriptedRouterAgent
}

func (a *recordThenInterruptAgent) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *recordThenInterruptAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.calls++
	first := a.calls == 1
	a.mu.Unlock()
	if !first {
		return a.inner.RunRouterTurn(ctx, req)
	}
	raw, err := json.Marshal(a.args)
	if err != nil {
		return RouterAgentResult{}, err
	}
	for _, spec := range req.Tools {
		if spec.Name == a.tool {
			if _, herr := spec.Handler(ctx, raw); herr != nil {
				return RouterAgentResult{}, herr
			}
		}
	}
	return RouterAgentResult{}, a.cause
}

func (a *recordThenInterruptAgent) CloseRouterSession(context.Context, string, string) error {
	return nil
}

// countActivitiesWithBody 数出带指定正文的活动行数（含隐藏行）：
// 副作用「恰好一次」的判据。
func countActivitiesWithBody(t *testing.T, f *routeFixture, body string) int {
	t.Helper()
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	count := 0
	for _, act := range all {
		if act.Body == body {
			count++
		}
	}
	return count
}

func TestRouterModel429TimeoutAndStreamInterruptDoNotCancelOrRepeatUnknownSideEffects(t *testing.T) {
	ctx := context.Background()

	t.Run("route mode: 429 fails visibly without cancel or fallback", func(t *testing.T) {
		f := newRouteFixture(t, RouterModeRoute)
		f.svc.SetRouterAgent(&failingRouterAgent{cause: errors.New("429: rate limit reached")})

		_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "继续推进", CommentWorkflowChoiceEmpty, nil)
		if err != nil {
			t.Fatalf("CreateUserActivity: %v", err)
		}
		decision := f.waitDecision(t, RouterDecisionFailed)
		if !strings.Contains(decision.Error, "429") {
			t.Fatalf("decision error = %q, want the 429 cause", decision.Error)
		}
		if len(decision.Actions) != 0 {
			t.Fatalf("failed 429 turn carries %d actions, want 0", len(decision.Actions))
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("task was cancelled by a 429 model failure")
		}
		if acts := f.runs(t); len(acts) != 0 {
			t.Fatalf("runs after 429 failure = %d, want 0 (no worker fallback)", len(acts))
		}
		act := f.reloadActivity(t, placeholder.ID)
		if act.Status != ActivityStatusFailed {
			t.Fatalf("placeholder status = %q, want failed", act.Status)
		}
		notice := waitRouterFailureNotice(t, f, ctx)
		if got := routerNoteBody(t, *notice); !strings.Contains(got, "429") {
			t.Fatalf("notice = %q, want it to carry the 429 cause", got)
		}
	})

	t.Run("route mode: stream interrupt keeps the recorded reply exactly once", func(t *testing.T) {
		f := newRouteFixture(t, RouterModeRoute)
		body := "中断前已经决定的回复"
		f.svc.SetRouterAgent(&failingRouterAgent{
			calls: []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": body}}},
			cause: errors.New("stream ended unexpectedly mid-response"),
		})

		if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我看下这个报错", CommentWorkflowChoiceEmpty, nil); err != nil {
			t.Fatalf("CreateUserActivity: %v", err)
		}
		decision := f.waitDecision(t, RouterDecisionApplied)
		if len(decision.Actions) != 1 || decision.Actions[0].Kind != RouterActionSay {
			t.Fatalf("actions = %d kinds=%v, want one salvaged say", len(decision.Actions), decision.Actions)
		}
		// task_activities 退役后：salvage 的回复正文只落决策动作（上面已断言），
		// 历史表零行，salvage 不制造第二份可见回复。
		assertNoDecisionReplyRows(t, f.store, "task-1", decision.ID)
		if got := countActivitiesWithBody(t, f, body); got != 0 {
			t.Fatalf("reply body leaked into task_activities history: %d rows", got)
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("task was cancelled by a stream interrupt")
		}
		if acts := f.runs(t); len(acts) != 0 {
			t.Fatalf("runs after stream interrupt = %d, want 0", len(acts))
		}
		// 流中断不是超时：不得写超时归因。
		if notice := findTimeoutNotice(t, f, ctx); notice != nil {
			t.Fatalf("timeout notice written for a stream interrupt: %q", routerNoteBody(t, *notice))
		}
	})

	t.Run("coordinate mode: 429 fails without retry and applies nothing", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		f := newCoordinateFixture(t, RouterModeCoordinate)
		f.stopLoop(t)
		f.setTaskStatus(t, "task-1", StatusRunning)
		f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "不该被应用的汇报"}}}
		agent := &flakyRouterAgent{failures: []error{errors.New("429 too many requests")}, inner: f.agent}
		f.svc.SetRouterAgent(agent)
		f.addUserActivity(t, "uact-429")
		ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "quota-429", UserActivityID: "uact-429"})

		if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
			t.Fatalf("consume: %v", err)
		}
		failed := f.waitEvent(t, ev.ID, RouterEventFailed)
		if failed.Attempt != 0 {
			t.Fatalf("attempt = %d, want 0 (quota failures are not retried)", failed.Attempt)
		}
		if got := agent.callCount(); got != 1 {
			t.Fatalf("agent calls = %d, want 1 (no retry burn on 429)", got)
		}
		// 未知副作用不应用：失败回合的记录随回合丢弃。
		acts, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
		if err != nil {
			t.Fatalf("ListIncludingHidden: %v", err)
		}
		for _, act := range acts {
			if act.Body == "不该被应用的汇报" {
				t.Fatalf("failed 429 turn applied its recorded action: %q", act.Body)
			}
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("running task was cancelled by a 429 model failure")
		}
		if task.Status != StatusRunning {
			t.Fatalf("task status = %q, want it to stay running", task.Status)
		}
	})

	t.Run("coordinate mode: stream interrupt retries once without replaying recorded side effects", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		f := newCoordinateFixture(t, RouterModeCoordinate)
		f.stopLoop(t)
		body := "同一条汇报"
		f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": body}}}
		agent := &recordThenInterruptAgent{
			tool:  "router_message_user",
			args:  map[string]any{"body": body},
			cause: errors.New("stream ended unexpectedly mid-response"),
			inner: f.agent,
		}
		f.svc.SetRouterAgent(agent)
		f.addUserActivity(t, "uact-stream")
		ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "stream-1", UserActivityID: "uact-stream"})

		if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
			t.Fatalf("first consume: %v", err)
		}
		var requeued RouterEvent
		waitForCondition(t, func() bool {
			requeued = f.eventByID(t, "task-1", ev.ID)
			return requeued.Status == RouterEventPending && requeued.Attempt == 1
		})

		if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
			t.Fatalf("second consume: %v", err)
		}
		f.waitEvent(t, ev.ID, RouterEventDone)
		if got := agent.callCount(); got != 2 {
			t.Fatalf("agent calls = %d, want 2 (initial + one retry)", got)
		}
		// 不重复：第一回合已记录未应用的动作被丢弃，重试回合的效果恰好落一次。
		// task_activities 退役后没有活动行可重复；「恰好一次」的判据落在决策
		// 动作上：全部决策里恰好一条带这条 say，且历史表零行。
		acts, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
		if err != nil {
			t.Fatalf("ListIncludingHidden: %v", err)
		}
		count := 0
		for _, act := range acts {
			if act.Body == body {
				count++
			}
		}
		if count != 0 {
			t.Fatalf("reply body leaked into task_activities history: %d rows", count)
		}
		sayCount := 0
		for _, decision := range f.decisions(t, "task-1") {
			for _, action := range decision.Actions {
				if action.Kind == RouterActionSay && action.Body == body {
					sayCount++
				}
			}
		}
		if sayCount != 1 {
			t.Fatalf("reply say appears %d times across decisions, want exactly 1 (recorded side effect not replayed)", sayCount)
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("task was cancelled by a stream interrupt")
		}
		first, err := f.events.DecisionByTurn(ctx, ev.TaskID, "stream-1")
		if err != nil {
			t.Fatalf("first decision: %v", err)
		}
		if first.Status != RouterDecisionFailed || !strings.Contains(first.Error, "stream ended") {
			t.Fatalf("first decision = %s %q, want failed with the stream reason", first.Status, first.Error)
		}
		if _, err := f.events.DecisionByTurn(ctx, ev.TaskID, "stream-1:a2"); err != nil {
			t.Fatalf("retry decision missing: %v", err)
		}
	})
}
