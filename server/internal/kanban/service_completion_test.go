package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// complete_task 的应用路径（Plan 2026-11-20 Task 5）：证据门通过 → 正式收尾；
// 不通过 → 停在原地，把缺口编号写给用户看。

func completionAction(summary string) RouterAction {
	return RouterAction{Kind: RouterActionComplete, Summary: summary, Reason: "按契约核对"}
}

func completionDecision(f *completionFixture, id string) RouterDecision {
	return RouterDecision{ID: id, TaskID: f.task.ID, RootID: f.root.ID, TriggerKind: RouterTriggerUserMessage}
}

// completionSystemRows 只取这次决策写的系统行，避免把任务里其它活动算进来。
func completionSystemRows(t *testing.T, f *completionFixture, prefix string) []*TaskActivity {
	t.Helper()
	rows, err := f.acts.ListIncludingHidden(context.Background(), f.task.ID)
	must(t, err, "ListIncludingHidden")
	var out []*TaskActivity
	for _, row := range rows {
		if strings.HasPrefix(row.ID, prefix) {
			out = append(out, row)
		}
	}
	return out
}

// completionNoticeEvents 取这次决策落的完成系统通知（G-WTQ 退役后通知不再落
// task_activities，结构化真值是 task_events；事件 ID 保留原确定性 ID）。
func completionNoticeEvents(t *testing.T, f *completionFixture, prefix string) []TaskEvent {
	t.Helper()
	events, err := f.store.ListEvents(context.Background(), f.task.ID)
	must(t, err, "ListEvents")
	var out []TaskEvent
	for _, event := range events {
		if event.Type == TaskEventCompletionNotice && strings.HasPrefix(event.ID, prefix) {
			out = append(out, event)
		}
	}
	return out
}

// completionNoticeBody 取通知载荷里的正文。
func completionNoticeBody(t *testing.T, event TaskEvent) string {
	t.Helper()
	var payload struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(event.Payload), &payload); err != nil {
		t.Fatalf("notice payload %q: %v", event.Payload, err)
	}
	return payload.Body
}

func countTaskEvents(t *testing.T, f *completionFixture, eventType string) int {
	t.Helper()
	events, err := f.store.ListEvents(context.Background(), f.task.ID)
	must(t, err, "ListEvents")
	count := 0
	for _, event := range events {
		if event.Type == eventType {
			count++
		}
	}
	return count
}

func TestCompleteTaskCommitsOnPass(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, &CompletionContract{
		Requirements: []CompletionRequirement{
			{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
		},
	})
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

	decision := completionDecision(f, "dec-pass")
	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction("三个文件改完，测试跑过")); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q, want success", task.Status)
	}
	if task.ResultSummary != "三个文件改完，测试跑过" {
		t.Fatalf("result summary = %q", task.ResultSummary)
	}

	completion, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found {
		t.Fatal("task_completion row missing after a passing completion")
	}
	if completion.Status != CompletionStatusCompleted {
		t.Fatalf("completion status = %q, want completed", completion.Status)
	}
	if completion.DecisionID != "dec-pass" || completion.RunID != f.run.ID {
		t.Fatalf("completion = %+v, want decision dec-pass on run %s", completion, f.run.ID)
	}
	if !strings.Contains(completion.ReportJSON, `"pass":true`) && !strings.Contains(completion.ReportJSON, `"Passed":true`) {
		t.Fatalf("report json does not record the passing verdict: %s", completion.ReportJSON)
	}

	// 完成证据不再落活动行（G-WTQ 退役）：证据真值是上面的结构化报告与
	// result_summary，收尾摘要只在任务上呈现一次。
	if rows := completionSystemRows(t, f, "completion-evidence:dec-pass"); len(rows) != 0 {
		t.Fatalf("evidence rows = %d, want 0 (completion evidence lives in task_completions)", len(rows))
	}
	if countTaskEvents(t, f, "completed") != 1 {
		t.Fatal("passing completion must finish the task exactly once")
	}
}

func TestCompleteTaskBlocksWithNumberedGaps(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, &CompletionContract{
		Requirements: []CompletionRequirement{
			{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build", Keys: []string{"files"}},
			{ID: "dist", Label: "产物存在", Kind: CompletionKindFileExists, Path: "dist/app.js"},
		},
	})
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
	must(t, f.store.UpdateTaskStatus(ctx, f.task.ID, StatusPending, false), "UpdateTaskStatus")

	decision := completionDecision(f, "dec-block")
	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction("做完了")); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusPending {
		t.Fatalf("blocked completion moved the task to %q, want waiting_user", task.Status)
	}

	completion, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found || completion.Status != CompletionStatusBlocked {
		t.Fatalf("completion = %+v found=%v, want a blocked row", completion, found)
	}

	notices := completionNoticeEvents(t, f, "completion-blocked:dec-block")
	if len(notices) != 1 {
		t.Fatalf("blocked notices = %d, want 1", len(notices))
	}
	body := completionNoticeBody(t, notices[0])
	for _, want := range []string{"1. ", "2. ", "files", "dist/app.js"} {
		if !strings.Contains(body, want) {
			t.Fatalf("blocked body missing %q:\n%s", want, body)
		}
	}
	if rows := completionSystemRows(t, f, "completion-blocked:"); len(rows) != 0 {
		t.Fatalf("blocked completion must not write activity rows, got %+v", rows)
	}
	if countTaskEvents(t, f, "completed") != 0 {
		t.Fatal("blocked completion must not finish the task")
	}
}

// unverified / 结果没落定这类缺口不再是独立的「等人确认」记录（2026-12-17 砍掉
// ConfirmCompletion 那一档）：照常按缺口驳回，文案指名 Router 能执行的定论动词。
// 这里没有可重试节点，所以驳回后仍会 parkForUser —— 但那是「补不了、要你介入」，
// 不再是一条独立的 needs_you 完成记录。
func TestCompleteTaskUnverifiedGapBlocksInsteadOfParking(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "unverified": true}, "")

	decision := completionDecision(f, "dec-unverified-gap")
	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction("做完了")); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	completion, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found || completion.Status != CompletionStatusBlocked {
		t.Fatalf("completion = %+v found=%v, want blocked", completion, found)
	}
	if countTaskEvents(t, f, "completed") != 0 {
		t.Fatal("unverified evidence must not finish the task")
	}
	notices := completionNoticeEvents(t, f, "completion-blocked:dec-unverified-gap")
	if len(notices) != 1 {
		t.Fatalf("blocked notices = %d, want 1", len(notices))
	}
	if body := completionNoticeBody(t, notices[0]); !strings.Contains(body, "router_reconcile_node") {
		t.Fatalf("blocked body 必须指名 Router 能执行的定论动词：\n%s", body)
	}
}

func TestCompleteTaskIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, &CompletionContract{
		Requirements: []CompletionRequirement{
			{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
		},
	})
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

	decision := completionDecision(f, "dec-twice")
	for i := 0; i < 2; i++ {
		if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction("做完了")); err != nil {
			t.Fatalf("applyCompleteTask #%d: %v", i+1, err)
		}
	}
	// 证据行退役后重放零行；幂等由完成记录与 completed 事件承载。
	if rows := completionSystemRows(t, f, "completion-evidence:dec-twice"); len(rows) != 0 {
		t.Fatalf("evidence rows = %d after replay, want 0", len(rows))
	}
	if countTaskEvents(t, f, "completed") != 1 {
		t.Fatalf("completed events = %d after replay, want 1", countTaskEvents(t, f, "completed"))
	}
}

// 直连任务没有契约、**机检不通过**时：复核是唯一还能判「做完了没有」的一环，
// 它不可用就必须 fail-closed 停下等人（复审 Critical 1 的另一半）。
//
// 机检全过的那一侧见 TestCompleteTaskNoRunWithMachinePassCommits：用户拍板改成
// 「机检说了算」，独立复核从例行关口降级成兜底。
func TestCompleteTaskNoRunWithoutVerifierParks(t *testing.T) {
	ctx := context.Background()
	f := newDirectCompletionFixture(t)
	f.addActivity(t, TaskActivity{ID: "msg-1", Type: ActivityTypeUserMessage, Body: "看下这个问题"})
	f.addActivity(t, TaskActivity{ID: "reply-1", Type: ActivityTypeAgentReply, Status: ActivityStatusRunning, ReplyToID: "msg-1"})
	must(t, f.store.UpdateTaskStatus(ctx, f.task.ID, StatusPending, false), "UpdateTaskStatus")

	decision := completionDecision(f, "dec-direct")
	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction("已经答复完了")); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status == StatusSuccess {
		t.Fatal("机检不通过、复核又不可用时不能宣告任务成功")
	}
	if countTaskEvents(t, f, "completed") != 0 {
		t.Fatal("复核不可用时不得写完成事件")
	}
	// 复核是后台回合，说明事件可能晚一拍才落地。
	deadline := time.Now().Add(5 * time.Second)
	for len(completionNoticeEvents(t, f, "completion-verifier-unavailable:dec-direct")) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("unavailable notices = %d, want 1：复核不可用要留下可核对的说明",
				len(completionNoticeEvents(t, f, "completion-verifier-unavailable:dec-direct")))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestCompleteTaskNoRunWithMachinePassCommits 机检三项全过就直接收尾，不再多跑
// 一个独立复核回合。此前直连任务无条件走复核：改一行代码也要等几分钟，复核还会
// 因为读不到足够上下文判 fail 把任务拦下来。
func TestCompleteTaskNoRunWithMachinePassCommits(t *testing.T) {
	ctx := context.Background()
	f := newDirectCompletionFixture(t)
	f.addActivity(t, TaskActivity{ID: "msg-1", Type: ActivityTypeUserMessage, Body: "看下这个问题"})
	f.addActivity(t, TaskActivity{ID: "reply-1", Type: ActivityTypeAgentReply, Status: ActivityStatusCompleted, Body: "已经答复了", ReplyToID: "msg-1"})
	must(t, f.store.UpdateTaskStatus(ctx, f.task.ID, StatusPending, false), "UpdateTaskStatus")

	decision := completionDecision(f, "dec-direct-pass")
	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction("已经答复完了")); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusSuccess {
		t.Fatalf("status = %q, want success：机检通过就该收尾", task.Status)
	}
	if countTaskEvents(t, f, "completed") != 1 {
		t.Fatalf("completed events = %d, want 1", countTaskEvents(t, f, "completed"))
	}
	record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if found && record.Status == CompletionStatusVerifying {
		t.Fatal("机检通过不该起复核回合：记录停在 verifying")
	}
}

// 现场（pc-wsl run-e95b496939d744c3）：turn_settled 那条决策已经收过尾，8 秒后
// run_settled 的**另一条**决策又发 complete_task，于是同一个任务被结算两次，
// finish 也又排了一次。commitCompletion 原有的重放守卫只认同一个 decisionID，
// 挡不住这种跨决策重放。
func TestCompleteTaskDoesNotResettleAcrossDecisions(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, &CompletionContract{
		Requirements: []CompletionRequirement{
			{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
		},
	})
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, completionDecision(f, "dec-first"), completionAction("三个文件改完，测试跑过")); err != nil {
		t.Fatalf("applyCompleteTask first: %v", err)
	}
	settled, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if settled.Status != StatusSuccess {
		t.Fatalf("first completion status = %q, want success", settled.Status)
	}
	completed := countTaskEvents(t, f, "completed")

	// 第二条决策带着已收口任务的当前快照重发收尾：必须是无操作。
	if err := f.svc.applyCompleteTask(ctx, f.store, settled, completionDecision(f, "dec-second"), completionAction("再收一次")); err != nil {
		t.Fatalf("applyCompleteTask second: %v", err)
	}
	if got := countTaskEvents(t, f, "completed"); got != completed {
		t.Fatalf("completed events = %d, want %d：第二条决策又结算了一次", got, completed)
	}
	if rows := completionSystemRows(t, f, "completion-evidence:dec-second"); len(rows) != 0 {
		t.Fatalf("second decision wrote %d evidence rows, want 0", len(rows))
	}
	again, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if again.ResultSummary != "三个文件改完，测试跑过" {
		t.Fatalf("result summary = %q, want the first decision's summary to stay authoritative", again.ResultSummary)
	}
	record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found || record.DecisionID != "dec-first" {
		t.Fatalf("completion record = %+v (found=%v), want the first decision to stay authoritative", record, found)
	}
}

// task_completion 以 task_id 为键，换轮时不删也不重置。守卫光看 status=completed
// 会把**上一轮**的记录当成本轮已收口，于是新一轮永远收不了尾。记录归到别的 run
// 时必须放行；记录里没有 run（老行）时无从区分，仍按已收口处理。
func TestCompletionGuardOnlyBlocksTheSameRound(t *testing.T) {
	ctx := context.Background()

	t.Run("record_from_another_round_does_not_block", func(t *testing.T) {
		f := newCompletionFixture(t, &CompletionContract{
			Requirements: []CompletionRequirement{
				{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
			},
		})
		f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
		if err := f.svc.applyCompleteTask(ctx, f.store, f.task, completionDecision(f, "dec-first"), completionAction("上一轮收的尾")); err != nil {
			t.Fatalf("applyCompleteTask first: %v", err)
		}
		// 把记录改判成上一轮的：本轮（run-c 之外）不该被它挡住。
		must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
			TaskID: f.task.ID, RunID: "run-previous-round", Status: CompletionStatusCompleted,
			DecisionID: "dec-first",
		}), "UpsertTaskCompletion")

		settled, err := f.store.GetTask(ctx, f.task.ID)
		must(t, err, "GetTask")
		if err := f.svc.applyCompleteTask(ctx, f.store, settled, completionDecision(f, "dec-next-round"), completionAction("这一轮再收")); err != nil {
			t.Fatalf("applyCompleteTask next round: %v", err)
		}
		record, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
		must(t, err, "GetTaskCompletion")
		if !found || record.DecisionID != "dec-next-round" {
			t.Fatalf("completion record = %+v (found=%v), want this round's decision to settle", record, found)
		}
		if record.RunID != "run-c" {
			t.Fatalf("record run = %q, want this round's run", record.RunID)
		}
	})

	t.Run("legacy_record_without_run_still_blocks", func(t *testing.T) {
		f := newCompletionFixture(t, &CompletionContract{
			Requirements: []CompletionRequirement{
				{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
			},
		})
		f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
		if err := f.svc.applyCompleteTask(ctx, f.store, f.task, completionDecision(f, "dec-legacy"), completionAction("收过尾")); err != nil {
			t.Fatalf("applyCompleteTask: %v", err)
		}
		must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
			TaskID: f.task.ID, RunID: "", Status: CompletionStatusCompleted, DecisionID: "dec-legacy",
		}), "UpsertTaskCompletion")

		settled, err := f.store.GetTask(ctx, f.task.ID)
		must(t, err, "GetTask")
		before := countTaskEvents(t, f, "completed")
		if err := f.svc.applyCompleteTask(ctx, f.store, settled, completionDecision(f, "dec-replay"), completionAction("再收一次")); err != nil {
			t.Fatalf("applyCompleteTask replay: %v", err)
		}
		if got := countTaskEvents(t, f, "completed"); got != before {
			t.Fatalf("completed events = %d, want %d：认不出轮次时宁可挡住重放", got, before)
		}
	})
}

// TestCompleteTaskDirectRowlessCommit 钉住 G-WTQ 退役后的直连收尾：新运行时的
// 任务没有用户留言活动行，机检不能再因为「读不到对话」把每一次完成声明都推给
// 只读复核回合 —— 那正是「莫名其妙拦住收尾」最大的单点来源。
func TestCompleteTaskDirectRowlessCommit(t *testing.T) {
	ctx := context.Background()
	f := newDirectCompletionFixture(t)

	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, completionDecision(f, "dec-direct"), completionAction("改完一行，测试跑过")); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q, want success：行-less 直连任务的完成声明应由机检直接收尾", task.Status)
	}
	if task.ResultSummary != "改完一行，测试跑过" {
		t.Fatalf("result summary = %q", task.ResultSummary)
	}
	completion, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found || completion.Status != CompletionStatusCompleted {
		t.Fatalf("completion = %+v found=%v, want completed（verifying 意味着又走了复核兜底）", completion, found)
	}
	if countTaskEvents(t, f, "completed") != 1 {
		t.Fatalf("completed events = %d, want 1", countTaskEvents(t, f, "completed"))
	}
}
