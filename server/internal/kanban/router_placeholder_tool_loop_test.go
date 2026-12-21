package kanban

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// D08（S12 验收矩阵）：模型调用工具占位符（DeferredToolPlaceholder / 未知工具名）
// 时，必须给出可理解的诊断且不循环。线上现场（llmux 会话）曾连续 11 次调用该
// 占位名。 kanban 侧的循环防线是：回合失败一次即落终态——普通留言路径不触发
// 修复轮（修复只针对「已记录但校验失败的动作」），事件路径不重排队，也不误取消任务。

const placeholderToolName = "DeferredToolPlaceholder"

// placeholderSpamAgent 模拟模型在同一回合内反复调用占位工具后被 harness 终止：
// 不论回合内尝试多少次，对 kanban 而言只是一次失败的模型回合。
type placeholderSpamAgent struct {
	mu       sync.Mutex
	attempts int // 每回合内被拒绝的占位调用次数
	turns    int
	rejected int
}

func (a *placeholderSpamAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.turns++
	a.rejected += a.attempts
	a.mu.Unlock()
	return RouterAgentResult{}, fmt.Errorf("tool not exposed: %s", placeholderToolName)
}

func (a *placeholderSpamAgent) CloseRouterSession(context.Context, string, string) error { return nil }

func (a *placeholderSpamAgent) snapshot() (turns, rejected int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.turns, a.rejected
}

// 行为：模型调用占位/未知工具时，普通留言回合一次失败、留可见诊断，
// 不修复、不重试、不回退 Worker、不取消任务。
func TestRouterPlaceholderToolCallDoesNotLoop(t *testing.T) {
	ctx := context.Background()

	t.Run("route mode: placeholder call settles once with a visible diagnostic", func(t *testing.T) {
		f := newRouteFixture(t, RouterModeRoute)
		f.agent.calls = []scriptedRouterCall{{tool: placeholderToolName}}

		_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我看下这个报错", CommentWorkflowChoiceEmpty, nil)
		if err != nil {
			t.Fatalf("CreateUserActivity: %v", err)
		}
		decision := f.waitDecision(t, RouterDecisionFailed)
		if !strings.Contains(decision.Error, placeholderToolName) {
			t.Fatalf("decision error = %q, want it to name the placeholder tool", decision.Error)
		}
		// 循环防线：恰好一个模型回合——没有修复轮、没有重试、没有再次派发。
		if got := len(f.agent.sessions); got != 1 {
			t.Fatalf("model turns = %d, want 1 (placeholder calls must not loop)", got)
		}
		if acts := f.runs(t); len(acts) != 0 {
			t.Fatalf("runs after failed placeholder turn = %d, want 0 (no worker fallback)", len(acts))
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("task was cancelled by a placeholder tool failure")
		}
		act := f.reloadActivity(t, placeholder.ID)
		if act.Status != ActivityStatusFailed {
			t.Fatalf("placeholder status = %q, want failed", act.Status)
		}
		notice := waitRouterFailureNotice(t, f, ctx)
		if got := routerNoteBody(t, *notice); !strings.Contains(got, placeholderToolName) {
			t.Fatalf("notice = %q, want the diagnostic to name the tool", got)
		}
		// 不是超时：不得写超时归因说明。
		if notice := findTimeoutNotice(t, f, ctx); notice != nil {
			t.Fatalf("timeout notice written for a non-timeout failure: %q", routerNoteBody(t, *notice))
		}
	})

	t.Run("route mode: in-turn placeholder spam still settles the turn once", func(t *testing.T) {
		f := newRouteFixture(t, RouterModeRoute)
		agent := &placeholderSpamAgent{attempts: 5}
		f.svc.SetRouterAgent(agent)

		_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "继续推进", CommentWorkflowChoiceEmpty, nil)
		if err != nil {
			t.Fatalf("CreateUserActivity: %v", err)
		}
		decision := f.waitDecision(t, RouterDecisionFailed)
		if !strings.Contains(decision.Error, placeholderToolName) {
			t.Fatalf("decision error = %q, want it to name the placeholder tool", decision.Error)
		}
		turns, rejected := agent.snapshot()
		if turns != 1 {
			t.Fatalf("model turns = %d, want 1 even after %d rejected placeholder attempts", turns, rejected)
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("task was cancelled by placeholder spam")
		}
		act := f.reloadActivity(t, placeholder.ID)
		if act.Status != ActivityStatusFailed {
			t.Fatalf("placeholder status = %q, want failed", act.Status)
		}
	})

	t.Run("coordinate mode: placeholder call fails without requeue or re-dispatch", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		f := newCoordinateFixture(t, RouterModeCoordinate)
		f.stopLoop(t)
		f.agent.calls = []scriptedRouterCall{{tool: placeholderToolName}}
		f.addUserActivity(t, "uact-placeholder")
		ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "placeholder-1", UserActivityID: "uact-placeholder"})

		if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
			t.Fatalf("consume: %v", err)
		}
		failed := f.waitEvent(t, ev.ID, RouterEventFailed)
		if failed.Attempt != 0 {
			t.Fatalf("attempt = %d, want 0 (unknown-tool errors are not retryable)", failed.Attempt)
		}
		if !strings.Contains(failed.LastError, placeholderToolName) {
			t.Fatalf("last_error = %q, want it to name the placeholder tool", failed.LastError)
		}
		if got := len(f.agent.sessions); got != 1 {
			t.Fatalf("model turns = %d, want 1", got)
		}
		// 终态防线：再消费一拍不得复活事件、不得再跑模型。
		if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
			t.Fatalf("second consume: %v", err)
		}
		again := f.eventByID(t, "task-1", ev.ID)
		if again.Status != RouterEventFailed || again.Attempt != 0 {
			t.Fatalf("event after second consume = %s attempt %d, want failed attempt 0", again.Status, again.Attempt)
		}
		if got := len(f.agent.sessions); got != 1 {
			t.Fatalf("model turns after re-consume = %d, want still 1 (no loop)", got)
		}
		decision, err := f.events.DecisionByTurn(ctx, ev.TaskID, "placeholder-1")
		if err != nil {
			t.Fatalf("decision lookup: %v", err)
		}
		if decision.Status != RouterDecisionFailed || !strings.Contains(decision.Error, placeholderToolName) {
			t.Fatalf("decision = %s %q, want failed naming the tool", decision.Status, decision.Error)
		}
		task, err := f.store.GetTask(ctx, "task-1")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == StatusCancelled {
			t.Fatal("task was cancelled by a placeholder tool failure")
		}
	})
}
