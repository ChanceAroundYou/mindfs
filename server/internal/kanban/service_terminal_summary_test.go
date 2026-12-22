package kanban

import (
	"context"
	"strings"
	"testing"
)

// 终态是卡片最显眼的事实。结果摘要不能停留在上一轮的「等你决定」：
// 终止时必须随状态一起刷新，失败/取消也要给出可读结论。
func TestTerminalStatusRefreshesResultSummary(t *testing.T) {
	ctx := context.Background()

	t.Run("operator reason wins", func(t *testing.T) {
		f := newCompletionFixture(t, nil)
		stale := "分支还剩 10 个未合入提交，待你决定 cherry-pick 还是 merge"
		if err := f.store.UpdateTaskResultSummary(ctx, f.task.ID, stale); err != nil {
			t.Fatalf("seed summary: %v", err)
		}

		detail, err := f.svc.setTaskStatus(ctx, f.root.ID, f.task.ID, StatusCancelled, "task_failed", "测试没过", true)
		if err != nil {
			t.Fatalf("setTaskStatus: %v", err)
		}
		if detail.Task.ResultSummary != "测试没过" {
			t.Fatalf("detail summary = %q, want terminal reason", detail.Task.ResultSummary)
		}
		task, err := f.store.GetTask(ctx, f.task.ID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.ResultSummary != "测试没过" {
			t.Fatalf("stored summary = %q, want terminal reason", task.ResultSummary)
		}
		if strings.Contains(task.ResultSummary, stale) {
			t.Fatalf("stored summary still carries the stale turn: %q", task.ResultSummary)
		}
	})

	t.Run("empty reason still updates with terminal state", func(t *testing.T) {
		f := newCompletionFixture(t, nil)
		if err := f.store.UpdateTaskResultSummary(ctx, f.task.ID, "等待你确认是否继续"); err != nil {
			t.Fatalf("seed summary: %v", err)
		}

		if _, err := f.svc.setTaskStatus(ctx, f.root.ID, f.task.ID, StatusCancelled, "cancelled", "", true); err != nil {
			t.Fatalf("setTaskStatus: %v", err)
		}
		task, err := f.store.GetTask(ctx, f.task.ID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if strings.TrimSpace(task.ResultSummary) == "" {
			t.Fatal("terminal cancel left the summary empty")
		}
		if strings.Contains(task.ResultSummary, "等待你确认") {
			t.Fatalf("summary still describes a pending decision: %q", task.ResultSummary)
		}
	})
}

// 内部故障（复核跑不起来）不能被包装成「需要你确认」：那是系统失败，
// 不是用户决定。此断言钉住提示文案的语义边界。
func TestVerifierUnavailableIsSystemFailureNotUserDecision(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	insertVerifierDecision(t, f, "dec-verify-system", "好了")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-verify-system"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}
	notices := completionNoticeEvents(t, f, "completion-verifier-unavailable:")
	if len(notices) != 1 {
		t.Fatalf("unavailable notices = %d, want 1", len(notices))
	}
	body := completionNoticeBody(t, notices[0])
	if strings.Contains(body, "需要你确认") {
		t.Fatalf("verifier failure is framed as a user decision: %q", body)
	}
	if !strings.Contains(body, "系统故障") && !strings.Contains(body, "复核不可用") {
		t.Fatalf("verifier failure body = %q, want explicit system failure", body)
	}
}

// 终态必须先保证摘要可写，再提交状态。若先提交终态、摘要写失败，调用方拿到
// 错误，但任务已是终态且没有事件/广播；终态守卫又让重试直接返回，永远补不上。
// 回归：摘要失败时状态不得先落终态，故障清除后重试必须收口。
func TestTerminalStatusSummaryFailureLeavesRetryable(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)

	const trigger = `CREATE TRIGGER fail_terminal_summary BEFORE UPDATE OF result_summary ON tasks BEGIN SELECT RAISE(ABORT, 'summary write blocked'); END`
	if _, err := f.store.db.ExecContext(ctx, trigger); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if _, err := f.svc.setTaskStatus(ctx, f.root.ID, f.task.ID, StatusSuccess, "completed", "全部节点通过", true); err == nil {
		t.Fatal("setTaskStatus err=nil, want summary write failure")
	}
	task, err := f.store.GetTask(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if isTerminalStatus(task.Status) {
		t.Fatalf("task status = %q after a failed summary write: terminal state committed before the summary, so the terminal guard blocks retry", task.Status)
	}

	if _, err := f.store.db.ExecContext(ctx, `DROP TRIGGER fail_terminal_summary`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if _, err := f.svc.setTaskStatus(ctx, f.root.ID, f.task.ID, StatusSuccess, "completed", "全部节点通过", true); err != nil {
		t.Fatalf("retry setTaskStatus: %v", err)
	}
	task, err = f.store.GetTask(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("GetTask after retry: %v", err)
	}
	if task.Status != StatusSuccess || task.ResultSummary != "全部节点通过" {
		t.Fatalf("after retry status=%q summary=%q, want success with terminal reason", task.Status, task.ResultSummary)
	}
	events, err := f.store.ListEvents(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	emitted := false
	for _, e := range events {
		if e.Type == "completed" {
			emitted = true
		}
	}
	if !emitted {
		t.Fatalf("retry did not emit the completed event: %#v", events)
	}
}
