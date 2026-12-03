package kanban

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// routeLaunchDispatched 判断同一个 (decision.ID, action.Seq) 的外部启动是否
// 已经发生过。运行期事件的 applied_seq 是观测值（见 AdvanceAppliedSeq），崩溃
// 可能在副作用已经启动、游标尚未推进时重放；用户留言走 ClaimAppliedSeq 闸门，
// 不需要第二层记账。
//
// started=true 只代表启动已经交给执行器（不是回合/Run 完成）。started=false
// 是「可能崩在记账与启动之间」的意图记录，此时用确定性活动/Run 证据判定：
// Agent 回合一旦开跑活动就离开 pending，Workflow 一旦建 Run 就有 run_id。
// 证据缺失时允许重新交付一次启动，避免意图记录把副作用永久吞掉。
func (s *ActivityService) routeLaunchDispatched(ctx context.Context, decision *RouterDecision, action RouterAction) (bool, error) {
	if decision == nil || decision.TriggerKind == RouterTriggerUserMessage {
		return false, nil
	}
	store := NewRouterStore(s.tasks.db)
	effect, err := store.RouteLaunchEffect(ctx, decision.ID, action.Seq)
	if errors.Is(err, ErrRouterLaunchEffectNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("query route launch effect: %w", err)
	}
	if effect.Started {
		return true, nil
	}
	effectID := routeEffectActivityID(decision, action)
	if effectID == "" {
		return false, nil
	}
	act, err := s.activities.Get(ctx, effectID)
	if errors.Is(err, ErrActivityNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("query route launch activity: %w", err)
	}
	switch action.Kind {
	case RouterActionMessageAgent:
		// failed 不算已启动：活动在真正交付执行器之前就可能被闸门拒绝成 failed，
		// 这不是 dispatch 证据。只有离开 pending 且未失败（running/completed 等）
		// 才说明 agent 回合确实开跑过。
		return act.Status != ActivityStatusPending && act.Status != ActivityStatusFailed, nil
	case RouterActionRunWorkflow:
		return strings.TrimSpace(act.RunID) != "", nil
	default:
		return false, nil
	}
}

func routeLaunchGuardKey(decisionID string, seq int) string {
	return strings.TrimSpace(decisionID) + "\x00" + strconv.Itoa(seq)
}

// lockRouteLaunch 取得逐键启动锁，返回幂等释放函数。与 lockWorkflowRunSession
// 同一套引用计数语义：refs 覆盖持有者与等待者，归零才摘除条目，避免长期进程里
// 每个决策留一把锁无限增长，也避免仍有人等待时换了一把新锁。
func lockRouteLaunch(decisionID string, seq int) func() {
	key := routeLaunchGuardKey(decisionID, seq)
	routeLaunchGuards.mu.Lock()
	lock := routeLaunchGuards.locks[key]
	if lock == nil {
		lock = &workflowFinishLock{}
		routeLaunchGuards.locks[key] = lock
	}
	lock.refs++
	routeLaunchGuards.mu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		routeLaunchGuards.mu.Lock()
		lock.refs--
		if lock.refs == 0 && routeLaunchGuards.locks[key] == lock {
			delete(routeLaunchGuards.locks, key)
		}
		routeLaunchGuards.mu.Unlock()
	}
}

// dispatchRouteLaunchOnce 把外部启动交给 launch，并用 (decision.ID, action.Seq)
// 的账本保证重放不会重复交付。记账发生在启动之后，失败时保留 pending 让下一次
// 重放可以重试；游标推进仍在调用方全部动作成功之后，不能提前。
//
// 整段判定与交付都在逐键锁内完成：否则两个并发调用者会同时读到「未启动」，
// 各自调用 launch，最后 Mark 互相覆盖引用。
func (s *ActivityService) dispatchRouteLaunchOnce(
	ctx context.Context,
	decision *RouterDecision,
	action RouterAction,
	launch func() (*TaskActivity, error),
) (*TaskActivity, error) {
	if decision == nil {
		return nil, errors.New("route launch decision required")
	}
	if decision.TriggerKind == RouterTriggerUserMessage {
		return launch()
	}
	unlock := lockRouteLaunch(decision.ID, action.Seq)
	defer unlock()
	dispatched, err := s.routeLaunchDispatched(ctx, decision, action)
	if err != nil {
		return nil, err
	}
	if dispatched {
		return nil, nil
	}
	store := NewRouterStore(s.tasks.db)
	// won=false 且无错误表示崩溃后残留的 pending 意图（可重试）：证据已经判定
	// 尚未真正启动，因此无论本次是否赢得 INSERT 都继续交付。类型不一致会在
	// Begin 内以 ErrRouterLaunchKindMismatch 拒绝。
	if _, err := store.BeginRouteLaunch(ctx, decision.ID, string(action.Kind), action.Seq); err != nil {
		return nil, fmt.Errorf("begin route launch seq %d: %w", action.Seq, err)
	}
	begun, err := launch()
	if err != nil {
		return nil, err
	}
	// 活动在交付前就被闸门拒绝时不算「已启动」：保留 pending 意图，下一次
	// 重放仍可重试，也不会把 failed 误记成 dispatch 成功。
	if begun == nil || begun.Status == ActivityStatusFailed {
		return begun, nil
	}
	if err := store.MarkRouteLaunchStarted(ctx, decision.ID, action.Seq, begun.ID, begun.RunID); err != nil {
		return begun, fmt.Errorf("mark route launch seq %d: %w", action.Seq, err)
	}
	return begun, nil
}

// ensureRouteLaunchActivity 为运行期启动动作准备可见回复行。没有 placeholder
// 时使用 (decision.ID, action.Seq) 的确定 effect ID：重放会命中同一行而不是
// 每次新建，启动账本也能用这行作为「副作用是否真的发生」的证据。用户留言
// 路径仍走原来的随机 ID（applied_seq 闸门负责去重）。
func (s *ActivityService) ensureRouteLaunchActivity(
	ctx context.Context,
	task Task,
	decision *RouterDecision,
	action RouterAction,
	state *routeApplyState,
	choice string,
) (*TaskActivity, error) {
	if act := state.take(); act != nil {
		return act, nil
	}
	if decision == nil || decision.TriggerKind == RouterTriggerUserMessage {
		return s.ensureAgentActivity(ctx, task, choice, nil)
	}
	effectID := routeEffectActivityID(decision, action)
	if effectID == "" {
		return s.ensureAgentActivity(ctx, task, choice, nil)
	}
	act := s.newAgentActivity(task, choice)
	act.ID = effectID
	created, err := s.activities.InsertOrIgnore(ctx, act)
	if err != nil {
		return nil, err
	}
	if created {
		s.broadcastCreated(act)
	}
	return act, nil
}
