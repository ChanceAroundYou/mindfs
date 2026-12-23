package kanban

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T0 现象基线（docs/plans/2026-12-23-task-lifecycle.md §T0/§T7/§T8）。
//
// 这里钉住两个**当前存在**的完成判定现象，用合成输入 + 实际完成判定入口
// （Service.EvaluateCompletion 与 applyCompleteTask）复现。断言记录的是今天的
// 行为，不是期望行为：T7（pending 假阻塞自动消除）与 T8（移除无条件合并门）
// 落地后，下面标了 [T7 翻转点] / [T8 翻转点] 的断言必须按新语义反向，且复现
// 输入保持不变 —— 同一份合成现场，翻转前后各跑一次才算数。
//
// 基线失败与新回归分列：本文件全绿 = 现象仍在；某条红了 = 现象已变（修复落地
// 或行为回归），按翻转点判性质，不当作普通测试失败吞掉。

// TestLCBaselinePendingFakeBlock 复现「pending 假阻塞」：完成契约与节点证据
// 全部成立，任务却因为一条**永远不会再被执行**的 pending 记录被判不通过。
//
// 两种合成现场：
//  1. 换轮遗留 Ask —— 提问绑在已被取代的旧 Run 与不在当前图里的节点上，本轮
//     没有任何入口能回答它，open_ask 守卫照样拦。
//  2. 不可投递的队列留言 —— 目标绑在旧 Run 的节点上，投递侧（ListPendingForTarget /
//     NextPending 只认 state=queued 且目标匹配当前绑定）永远选不中它，
//     no_pending_messages 守卫照样按「还有 N 条待投递」拦。
//
// [T7 翻转点] 假阻塞自动消除后：两个现场都应当 Passed=true（过期 Ask 自动失效、
// 不可投递留言不再计数），applyCompleteTask 直接收尾。必要交付真缺失时才驳回。
func TestLCBaselinePendingFakeBlock(t *testing.T) {
	ctx := context.Background()

	t.Run("stale_round_ask_blocks_settled_round", func(t *testing.T) {
		f := newCompletionFixture(t, nodeDoneContract())
		f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

		// 合成现场：上一轮的节点提问，Run 已被取代、节点不在当前图里。
		asks := NewPendingAskStore(f.store.db)
		ask, err := asks.CreatePendingAsk(ctx, PendingAskCreate{
			ID: "ask-stale-round", TaskID: f.task.ID, RootID: f.root.ID,
			RunflowID: "run-superseded", NodeID: "old-node",
			Source: PendingAskSourceNode, Kind: PendingAskKindQuestion,
			SessionKey: "sess-old", ToolCallID: "call-old",
			Questions: []PendingAskQuestion{{ID: "q1", Question: "旧轮的问题", AllowFreeText: true}},
		})
		must(t, err, "CreatePendingAsk stale ask")
		if ask.Status != PendingAskStatusPending {
			t.Fatalf("ask status = %q, want pending (baseline input)", ask.Status)
		}

		// 假阻塞的证据：这条 Ask 绑的 Run 不是当前 Run，节点不在当前图里，
		// 本轮不存在能回答它的执行体 —— 它只是库里的遗留行。
		current, err := f.store.RunflowForTask(ctx, f.task.ID)
		must(t, err, "RunflowForTask")
		if current.ID == ask.RunflowID {
			t.Fatalf("baseline input broken: ask run %q is also the current run", ask.RunflowID)
		}
		for _, node := range current.Graph.Nodes {
			if node.ID == ask.NodeID {
				t.Fatalf("baseline input broken: stale node %q is in the current graph", ask.NodeID)
			}
		}

		// [基线现象] 完成判定被这条假 pending 拦住。
		report := f.evaluate(t)
		if report.Passed {
			t.Fatalf("baseline flip check: stale-round ask stopped blocking — update this test per T7: %+v", report)
		}
		item := completionItem(t, report, "no_blocking_asks")
		if item.Pass || !strings.Contains(item.Detail, "ask-stale-round") && !strings.Contains(item.Detail, "old-node") {
			t.Fatalf("no_blocking_asks = %+v, want failure naming the stale ask", item)
		}

		// 实际入口同样收不了尾：blocked、零完成事件。
		if err := f.svc.applyCompleteTask(ctx, f.store, f.task,
			completionDecision(f, "dec-stale-ask"), completionAction("做完了")); err != nil {
			t.Fatalf("applyCompleteTask: %v", err)
		}
		record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
		must(t, err, "GetTaskCompletion")
		if !found || record.Status != CompletionStatusBlocked {
			t.Fatalf("completion = %+v found=%v, want blocked", record, found)
		}
		if countTaskEvents(t, f, "completed") != 0 {
			t.Fatal("stale-round ask must not have blocked completion; flip per T7")
		}
	})

	t.Run("undeliverable_queued_message_blocks_settled_round", func(t *testing.T) {
		f := newCompletionFixture(t, nodeDoneContract())
		f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

		// 合成现场：留言绑在旧 Run 的节点上。目标绑定不完整匹配当前执行，
		// 投递侧永远选不中它。
		queue := f.store.MessageQueue()
		msg, _, err := queue.Enqueue(ctx, QueuedMessage{
			ID: "qmsg-stale-target", RootID: f.root.ID, TaskID: f.task.ID,
			TargetKind: MessageTargetNode, RunflowID: "run-superseded", NodeID: "old-node",
			Body: "旧轮的留言", IdempotencyKey: "stale-target-1",
		})
		must(t, err, "Enqueue stale-target message")
		if msg.State != MessageStateQueued {
			t.Fatalf("msg state = %q, want queued (baseline input)", msg.State)
		}

		// 假阻塞的证据：投递侧对当前图里每个节点 + Router 通道都选不中这条留言。
		candidates := 0
		targets := []MessageTarget{{TaskID: f.task.ID, Kind: MessageTargetRouter}}
		for _, node := range f.run.Graph.Nodes {
			targets = append(targets, MessageTarget{
				TaskID: f.task.ID, Kind: MessageTargetNode, RunflowID: f.run.ID, NodeID: node.ID,
			})
		}
		for _, target := range targets {
			list, err := queue.ListPendingForTarget(ctx, target)
			must(t, err, "ListPendingForTarget")
			candidates += len(list)
		}
		if candidates != 0 {
			t.Fatalf("baseline input broken: delivery side can still pick the stale message (%d candidates)", candidates)
		}

		// [基线现象] 计数守卫仍然按「还有 1 条待投递」拦下完成。
		report := f.evaluate(t)
		if report.Passed {
			t.Fatalf("baseline flip check: undeliverable message stopped blocking — update this test per T7: %+v", report)
		}
		item := completionItem(t, report, "no_pending_messages")
		if item.Pass || !strings.Contains(item.Detail, "old-node") {
			t.Fatalf("no_pending_messages = %+v, want failure naming the undeliverable target", item)
		}

		if err := f.svc.applyCompleteTask(ctx, f.store, f.task,
			completionDecision(f, "dec-stale-msg"), completionAction("做完了")); err != nil {
			t.Fatalf("applyCompleteTask: %v", err)
		}
		record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
		must(t, err, "GetTaskCompletion")
		if !found || record.Status != CompletionStatusBlocked {
			t.Fatalf("completion = %+v found=%v, want blocked", record, found)
		}
		if countTaskEvents(t, f, "completed") != 0 {
			t.Fatal("undeliverable message must not have blocked completion; flip per T7")
		}
	})

	t.Run("inert_pending_node_row_blocks_passed_contract", func(t *testing.T) {
		// 节点级 pending 场景：契约声明的证据全部成立（产物在场），但图里一个
		// 节点行停在 pending —— 没有会话绑定、没有任何执行体在推进它，守卫照样
		// 按「还没有结论或仍在运行」拦。系统自己的活性查询（liveNodeTurnExists）
		// 也把这种陈旧 pending 行当成「还在生成」（只排除 recovery_required）。
		//
		// 这一档的假/真之分留给 T5/T7 裁决（已完成补结算 / 自动消除 vs 必要作业
		// 未完确实该拦）：这里只记录今天的现象，翻转点随裁决落定。
		f := newCompletionFixture(t, &CompletionContract{Requirements: []CompletionRequirement{
			{ID: "report", Label: "报告存在", Kind: CompletionKindFileExists, Path: "report.txt"},
		}})
		must(t, os.WriteFile(filepath.Join(f.root.RootPath, "report.txt"), []byte("done\n"), 0o644), "write report")
		// 节点行停在 pending：无 pending_reason、无会话、无进程 —— 合成现场里
		// 没有任何东西会再推进它。
		f.addAttempt(t, "build", RunflowNodePending, nil, "")

		report := f.evaluate(t)
		if report.Passed {
			t.Fatalf("baseline flip check: inert pending row stopped blocking — update this test per T5/T7: %+v", report)
		}
		// 假阻塞的证据：声明的完成证据成立，拦路的只有那条没有执行体的 pending 行。
		if item := completionItem(t, report, "report"); !item.Pass {
			t.Fatalf("report item = %+v, want pass: declared evidence holds", item)
		}
		item := completionItem(t, report, "necessary_nodes_ready")
		if item.Pass || !strings.Contains(item.Detail, "build") {
			t.Fatalf("necessary_nodes_ready = %+v, want failure naming the inert pending node", item)
		}

		if err := f.svc.applyCompleteTask(ctx, f.store, f.task,
			completionDecision(f, "dec-inert-pending"), completionAction("做完了")); err != nil {
			t.Fatalf("applyCompleteTask: %v", err)
		}
		record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
		must(t, err, "GetTaskCompletion")
		if !found || record.Status != CompletionStatusBlocked {
			t.Fatalf("completion = %+v found=%v, want blocked", record, found)
		}
		if countTaskEvents(t, f, "completed") != 0 {
			t.Fatal("inert pending row must not have blocked completion; flip per T5/T7")
		}
	})
}

// TestLCBaselineDeliveredUnmergedRepeatBlock 复现「已交付未合并反复阻塞」：
// 开发已交付（产物已提交到任务分支、契约证据成立），完成判定因为「分支还没
// 合并」这一条**无条件合并门**每轮都驳回，把补做预算一轮轮烧光，任务停在
// pending 等人 —— 期间没有任何新工作发生。
//
// [T8 翻转点] 移除无条件合并门后：已保存且契约通过的契约通过的任务在未合并时应能完成；
// 只有明示要求合并/部署时才核对合并事实。届时这里的驳回断言与预算耗尽断言
// 全部反向，且「合并后仍不重复合并」要另测。
func TestLCBaselineDeliveredUnmergedRepeatBlock(t *testing.T) {
	ctx := context.Background()
	mainDir := t.TempDir()
	gitForTest(t, mainDir, "init", "-q", "-b", "main")
	gitForTest(t, mainDir, "config", "user.email", "test@example.com")
	gitForTest(t, mainDir, "config", "user.name", "test")
	must(t, os.WriteFile(filepath.Join(mainDir, "README.md"), []byte("base\n"), 0o644), "write readme")
	gitForTest(t, mainDir, "add", "README.md")
	gitForTest(t, mainDir, "commit", "-qm", "base")

	f := newCompletionFixtureAt(t, mainDir, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "开发完成"}, "")

	wt := filepath.Join(t.TempDir(), "task-delivered")
	gitForTest(t, mainDir, "worktree", "add", "-q", "-b", "task-delivered", wt)
	task := f.task
	task.CreateWorktree = true
	task.WorktreeBuilt = true
	task.WorktreeBranch = "task-delivered"
	task.WorktreePath = wt
	must(t, f.store.UpdateTask(ctx, task), "UpdateTask")
	f.task = task

	// 已交付：产物提交在任务分支上（合并是另一个操作，没发生）。
	must(t, os.WriteFile(filepath.Join(wt, "feature.go"), []byte("package main\n"), 0o644), "write feature")
	gitForTest(t, wt, "add", "feature.go")
	gitForTest(t, wt, "commit", "-qm", "delivered work")

	// [基线现象 1] 契约证据成立，唯一缺口是无条件合并门。
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("baseline flip check: unmerged worktree stopped blocking — update this test per T8: %+v", report)
	}
	if item := completionItem(t, report, "build-done"); !item.Pass {
		t.Fatalf("build-done = %+v, want pass: delivery evidence holds, only the merge gate blocks", item)
	}
	item := completionItem(t, report, "worktree_finish")
	if item.Pass || !strings.Contains(item.Detail, "合并") {
		t.Fatalf("worktree_finish = %+v, want unmerged detail", item)
	}

	// [基线现象 2] 反复阻塞：同一缺口逐轮驳回，补做预算烧到耗尽，任务停在
	// pending，期间没有合并、没有新提交 —— 阻塞与被阻塞的事实无关。
	var blockedBodies []string
	for round, decisionID := range []string{"dec-merge-1", "dec-merge-2", "dec-merge-3"} {
		current, err := f.store.GetTask(ctx, f.task.ID)
		must(t, err, "GetTask")
		if err := f.svc.applyCompleteTask(ctx, f.store, current,
			completionDecision(f, decisionID), completionAction("开发完成，已提交")); err != nil {
			t.Fatalf("applyCompleteTask round %d: %v", round+1, err)
		}
		record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
		must(t, err, "GetTaskCompletion")
		if !found || record.Status != CompletionStatusBlocked {
			t.Fatalf("round %d: completion = %+v found=%v, want blocked", round+1, record, found)
		}
		if record.RepairsUsed != round+1 {
			t.Fatalf("round %d: repairs_used = %d, want %d", round+1, record.RepairsUsed, round+1)
		}
		if countTaskEvents(t, f, "completed") != 0 {
			t.Fatalf("round %d: task completed despite the merge gate", round+1)
		}
		notices := completionNoticeEvents(t, f, "completion-blocked:"+decisionID)
		if round < 2 {
			// 预算内（第 1、2 轮）每轮一条去重的 completion_blocked 通知。
			if len(notices) != 1 {
				t.Fatalf("round %d: blocked notices = %d, want 1", round+1, len(notices))
			}
			body := completionNoticeBody(t, notices[0])
			if !strings.Contains(body, "合并") {
				t.Fatalf("round %d: blocked body missing merge gap:\n%s", round+1, body)
			}
			blockedBodies = append(blockedBodies, body)
		} else if len(notices) != 0 {
			t.Fatalf("round %d: exhausted round must not emit completion_blocked notice", round+1)
		}
	}

	// 第三轮耗尽预算：落成超限说明，不再有新的 completion_blocked 事件。
	if notices := completionNoticeEvents(t, f, "completion-exhausted:dec-merge-3"); len(notices) != 1 {
		t.Fatalf("exhausted notices = %d, want 1", len(notices))
	}
	settled, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if settled.Status != StatusPending {
		t.Fatalf("task status = %q after exhaustion, want pending（等人介入）", settled.Status)
	}
	// 每一轮驳回的理由逐字相同：阻塞的是同一条合并门，不是新事实。
	if blockedBodies[0] != blockedBodies[1] {
		t.Fatalf("blocked rounds differ:\n%q\n%q", blockedBodies[0], blockedBodies[1])
	}
	// Git 事实没动过：分支从未合并进 main，交付提交仍只在任务分支上。
	// 方向注意：`git branch --merged <ref>` 列的是已并入 <ref> 的分支，
	// 所以必须对 main 查，不能对任务分支查（那会把任务分支自己也列进来）。
	merged := gitForTest(t, mainDir, "branch", "--merged", "main")
	if strings.Contains(merged, "task-delivered") {
		t.Fatal("baseline input broken: task branch unexpectedly merged into main")
	}
	delivered := strings.TrimSpace(gitForTest(t, mainDir, "rev-list", "--count", "main..task-delivered"))
	if delivered == "0" || delivered == "" {
		t.Fatal("baseline input broken: delivered commits are missing from the task branch")
	}
}
