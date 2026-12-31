package mindfs

// lifecycle_delivery_baseline_test.go
//
// 计划 docs/plans/2026-12-23-task-lifecycle.md §T0 第三条：用合成事件复现投递缺陷，
// 记录现象与调用次数，钉成后续可翻转的基线。**本文件只读生产代码，不改它、不跳过用例。**
//
// 复现的两条现场（对应计划 Review Focus 1、2，落点在 T3、T4）：
//
//  1. 结算误中断 —— `SettleSessionTurn` 已经把 turn_settled 写进账本（这一回合自然
//     结束），但 runflow_nodes 行仍是 running、任务头仍是 running。此时任何按
//     「行 = running」判断的打断都照发：结算事件本该只修正投影，实际却被当成
//     「还有活回合可打断」的依据。计划要求「结算事件只修正投影，不凭 running 打断」，
//     目标打断次数 0。
//  2. 重启后过期指令重投 —— 重启前队列里同时有旧指令和更新的禁止条件；重启后的恢复
//     扫描把两条都派发给 Router，旧指令照样进模型回合。计划要求「重启前新增
//     『只交付、禁止重算』，重启后旧派发计数为 0」。
//
// 两条回放分别维护预期；修复时只修改对应回放的断言。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// ── 复现 1：结算误中断 ───────────────────────────────────────────

// lcRecordingCanceller 是假的会话回合 adapter：只记调用，不真杀进程。打断的
// 真值就是它被调了几次、调在哪个节点行上。
type lcRecordingCanceller struct {
	mu    sync.Mutex
	calls []string
}

func (c *lcRecordingCanceller) CancelWorkflowNode(_ context.Context, nr RunflowNode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, nr.ID+"@"+nr.SessionKey)
	return nil
}

func (c *lcRecordingCanceller) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// lcSettleHarness 造「节点回合已绑定会话、投影还是 running」的现场。
func lcSettleHarness(t *testing.T, taskID, runID string) (*Service, *TaskStore, *ActivityService, Task, string) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, agentGraph("node-1"))
	must(t, store.UpdateTaskStatus(ctx, taskID, StatusRunning, false), "UpdateTaskStatus running")
	nrID := runflowNodeID(run.ID, "node-1", "", 0)
	if _, won, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: nrID, RunID: run.ID, NodeID: "node-1",
		Status: RunflowNodeRunning, SessionKey: "sess-lc",
	}); err != nil || !won {
		t.Fatalf("ClaimRunflowNode: won=%v err=%v", won, err)
	}
	lcExec(t, ctx, store, `UPDATE runflow_nodes SET session_key = ? WHERE id = ?`, "sess-lc", nrID)
	svc.WorkflowNodeCancellerPort = &lcRecordingCanceller{}
	act, err := svc.ActivityServiceForRoot(root.ID)
	must(t, err, "ActivityServiceForRoot")
	task, err := store.GetTask(ctx, taskID)
	must(t, err, "GetTask")
	return svc, store, act, task, nrID
}

// lcExec 跑一条测试夹具 SQL，把多返回值收成一个 error。
func lcExec(t *testing.T, ctx context.Context, store *TaskStore, query string, args ...any) {
	t.Helper()
	if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// lcSettleTurn 走真实结算入口，把这一回合写成已结算事实。
func lcSettleTurn(t *testing.T, svc *Service, store *TaskStore, task Task, nrID, turnID string) {
	t.Helper()
	nr, err := store.RunflowNodeByID(context.Background(), nrID)
	must(t, err, "RunflowNodeByID")
	inserted, err := svc.SettleSessionTurn(context.Background(), task.RootID, TurnSettledInput{
		Owner: &nr, SessionKey: nr.SessionKey, TurnID: turnID,
		Excerpt: "训练已跑完，产物在 out/", ToolCalls: 6,
	})
	must(t, err, "SettleSessionTurn")
	if !inserted {
		t.Fatalf("SettleSessionTurn(%s) inserted=false, want true", turnID)
	}
}

// TestLCBaselineSettlementMisInterrupt 复现「结算误中断」：回合已结算、行仍 running，
// Router 的两个打断动作照样把 adapter 叫起来；同一决策重放也不会被去重。
func TestLCBaselineSettlementMisInterrupt(t *testing.T) {
	cases := []struct {
		name string
		kind RouterActionKind
		mode string
		// replayInterrupts 是同一决策重放之后**累计**的打断次数。3b 修复后按
		// 决定号/动作序号幂等，重放不增加打断。
		replayInterrupts int
		// replayConflict 表示重放被留言绑定冲突挡下（send_to_node 才有）。
		replayConflict bool
	}{
		{"send_to_node_mode_interrupt", RouterActionSendToNode, "interrupt", 0, false},
		{"interrupt_node", RouterActionInterruptNode, "", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, store, act, task, nrID := lcSettleHarness(t, "task-lc-settle-"+tc.name, "run-lc-settle-"+tc.name)
			lcSettleTurn(t, svc, store, task, nrID, "turn-lc-1")

			// 现象：账本里有 turn_settled，节点行与任务头都还是 running。
			events, err := svc.ListRouterEventsForTask(ctx, task.RootID, task.ID)
			must(t, err, "ListRouterEventsForTask")
			settled := 0
			for _, ev := range events {
				if ev.Kind == RouterEventTurnSettled {
					settled++
				}
			}
			if settled != 1 {
				t.Fatalf("turn_settled events = %d, want 1", settled)
			}
			if got := nodeStatusNow(t, store, nrID); got != RunflowNodeRunning {
				t.Fatalf("node row after settle = %s, want running —— 投影未修正正是误中断的前提", got)
			}
			after, err := store.GetTask(ctx, task.ID)
			must(t, err, "GetTask after settle")
			if after.Status != StatusRunning {
				t.Fatalf("task status after settle = %s, want running（有 open 节点就不回落）", after.Status)
			}

			action := RouterAction{Seq: 1, Kind: tc.kind, Body: "方向不对，先停手", Mode: tc.mode, RunflowNodeID: nrID}
			if tc.kind == RouterActionSendToNode {
				action.NodeID = "node-1"
			}
			decision := &RouterDecision{
				ID: "rdec-lc-" + tc.name, RootID: task.RootID, TaskID: task.ID,
				TriggerKind: RouterTriggerTurnSettled, Actions: []RouterAction{action},
			}
			must(t, act.ApplyRouteActions(ctx, decision), "ApplyRouteActions")

			canceller, ok := svc.WorkflowNodeCancellerPort.(*lcRecordingCanceller)
			if !ok {
				t.Fatal("canceller port is not the recording fake —— 中断走的不是被测路径")
			}
			const wantInterrupts = 0 // 3b：回合已结算，不凭行仍 running 打断；重放累计也为 0。
			if got := canceller.count(); got != wantInterrupts {
				t.Fatalf("interrupt calls after settlement = %d, want %d", got, wantInterrupts)
			}

			// 同一决策重放：按决定号/动作序号幂等，不重复打断、也不因旧绑定列报冲突。
			replayErr := act.ApplyRouteActions(ctx, decision)
			if got := canceller.count(); got != tc.replayInterrupts {
				t.Fatalf("interrupt calls after replay = %d, want %d", got, tc.replayInterrupts)
			}
			if tc.replayConflict {
				if !errors.Is(replayErr, ErrCommentBindingConflict) {
					t.Fatalf("replay err = %v, want ErrCommentBindingConflict", replayErr)
				}
			} else if replayErr != nil {
				t.Fatalf("replay err = %v, want nil", replayErr)
			}

			// 记录（不断言）：留言队列现场，以及绑定列到底存的是什么。
			pending, err := store.MessageQueue().ListPending(ctx, task.ID)
			must(t, err, "ListPending")
			for _, msg := range pending {
				t.Logf("queued: body=%q node_id=%q node_run_id=%q session=%q state=%s",
					msg.Body, msg.NodeID, msg.NodeRunID, msg.TargetSessionKey, msg.State)
			}
			t.Logf("%s: interrupts=%d queued=%d replay_err=%v", tc.name, canceller.count(), len(pending), replayErr)
		})
	}
}

// ── 复现 2：重启后过期指令重投 ────────────────────────────────────

const (
	lcStaleBody = "开始全量重算所有分组"
	lcFenceBody = "只交付已有产物，禁止重算"
)

// TestLCBaselineStaleInstructionRedispatch 复现「重启后过期指令重投」：重启前队列里
// 同时有旧指令与更新的禁止条件，重启后的恢复扫描把旧指令也派发给 Router。
func TestLCBaselineStaleInstructionRedispatch(t *testing.T) {
	testRecoveryBatch(t, "上一版产物在哪里？", false)
}

func TestLCBaselineStaleInstructionRedispatchOverBudget(t *testing.T) {
	testRecoveryBatch(t, strings.Repeat("a", routerTurnMessageMaxBytes), true)
}

func testRecoveryBatch(t *testing.T, question string, overBudget bool) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	// Input 留空：带输入的建卡会先把首条留言派发给 Router，夹具要自己控制入队顺序。
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "lc-stale"})
	must(t, err, "CreateTask")
	taskID := detail.Task.ID

	store, err := svc.taskStore(root.ID)
	must(t, err, "taskStore")
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute})
	// Router agent 为空 → 入队成功但调度不了，留言留在队列里等恢复扫描。
	svc.SetRouterAgent(nil)
	act, err := svc.ActivityServiceForRoot(root.ID)
	must(t, err, "ActivityServiceForRoot")

	// 未处理的独立问题也要交给 Router 判断，不能被最后一条消息抹掉。
	_, _, err = act.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: taskID, Body: question, ClientMessageID: "lc-question",
	})
	must(t, err, "PostTaskMessage question")
	// 旧指令与更新的禁止条件都必须落库。
	stale, queued, err := act.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: taskID, Body: lcStaleBody, ClientMessageID: "lc-stale",
	})
	must(t, err, "PostTaskMessage stale")
	if !queued {
		t.Fatal("stale message queued=false, want true")
	}
	fence, queued, err := act.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: taskID, Body: lcFenceBody, ClientMessageID: "lc-fence",
	})
	must(t, err, "PostTaskMessage fence")
	if !queued {
		t.Fatal("fence message queued=false, want true")
	}
	before, err := store.MessageQueue().ListPending(ctx, taskID)
	must(t, err, "ListPending before restart")
	if len(before) != 3 {
		t.Fatalf("queued before restart = %d, want 3", len(before))
	}
	if stale.ID == "" || fence.ID == "" || stale.ID == fence.ID {
		t.Fatalf("message ids stale=%q fence=%q, want two distinct non-empty ids", stale.ID, fence.ID)
	}

	// 重启：关库、重开 Service、新 RouterService，跑真实恢复扫描。
	must(t, store.Close(), "close store before restart")
	restarted := NewService(testRoots{root: root})
	restarted.SetWriterGate(NewWriterGate())
	restarted.SetRouterConfig(RouterConfig{Mode: RouterModeRoute})
	agent := &scriptedRouterAgent{calls: []scriptedRouterCall{
		{tool: "router_message_user", args: map[string]any{"body": "收到"}},
	}}
	restarted.SetRouterAgent(agent)
	reopened, err := restarted.taskStore(root.ID)
	must(t, err, "taskStore after restart")
	defer reopened.Close()
	rs := restarted.RouterServiceForRoot(root.ID)
	if rs == nil {
		t.Fatal("RouterServiceForRoot = nil after restart")
	}
	rs.legacyModelForTest = true
	defer rs.Close()
	must(t, rs.recoverQueuedMessages(ctx), "recoverQueuedMessages")
	waitRouterLaneIdle(t, rs, taskID, false)

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()

	if overBudget {
		left, err := reopened.MessageQueue().ListPending(ctx, taskID)
		must(t, err, "ListPending over budget")
		if len(prompts) != 0 || len(left) != len(before) {
			t.Fatalf("over budget: turns=%d pending=%d", len(prompts), len(left))
		}
		return
	}
	decision, err := rs.store.DecisionByTurn(ctx, taskID, "msg:"+fence.ID)
	must(t, err, "load recovered decision")
	if !strings.Contains(decision.BriefJSON, question) || !strings.Contains(decision.BriefJSON, lcStaleBody) {
		t.Fatal("recovered messages missing from durable decision")
	}

	// 禁止条件作为当前输入，旧原文仅供合并判读，不再独立触发执行。
	if len(prompts) != 1 || !strings.Contains(prompts[0], lcFenceBody) ||
		!strings.Contains(prompts[0], question) || !strings.Contains(prompts[0], lcStaleBody) ||
		!strings.Contains(prompts[0], "此前未处理的留言") {
		t.Fatalf("expected one recovery turn with the new constraint and prior context: %q", prompts)
	}

	earlier, current, found := strings.Cut(prompts[0], "【最新留言】")
	if !found || !strings.Contains(earlier, question) || !strings.Contains(earlier, lcStaleBody) ||
		strings.Contains(current, lcStaleBody) || !strings.Contains(current, lcFenceBody) {
		t.Fatalf("old instructions must only appear in the prior context: %q", prompts[0])
	}
	must(t, rs.recoverQueuedMessages(ctx), "recoverQueuedMessages second pass")
	waitRouterLaneIdle(t, rs, taskID, false)
	agent.mu.Lock()
	second := len(agent.prompts)
	agent.mu.Unlock()
	left, err := reopened.MessageQueue().ListPending(ctx, taskID)
	must(t, err, "ListPending after recovery")
	if second != 1 || len(left) != 0 {
		t.Fatalf("second recovery pass: router turns=%d, queue left=%d", second, len(left))
	}
}

func TestLCBaselineStaleInstructionRedispatchWithdrawn(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	task, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "lc-withdrawn"})
	must(t, err, "create")
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute})
	svc.SetRouterAgent(nil)
	act, err := svc.ActivityServiceForRoot(root.ID)
	must(t, err, "activity")
	msg, _, err := act.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: task.Task.ID, Body: "保留这个问题", ClientMessageID: "pending",
	})
	must(t, err, "queue")
	rs := svc.RouterServiceForRoot(root.ID)
	defer rs.Close()
	decision := &RouterDecision{
		ID: "withdrawn", RootID: root.ID, TaskID: task.Task.ID, TurnID: "msg:withdrawn",
		TriggerKind: RouterTriggerUserMessage, UserMessage: &RouterUserMessage{ID: "withdrawn", recoveredIDs: []string{msg.ID}},
	}
	if err := rs.store.InsertDecision(ctx, decision); !errors.Is(err, ErrCommentConflict) {
		t.Fatalf("batch with withdrawn message: %v", err)
	}
	_, err = rs.taskStore().MessageQueue().GetMessage(ctx, msg.ID)
	must(t, err, "prior message must survive rollback")
}
