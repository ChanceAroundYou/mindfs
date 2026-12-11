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

		detail, err := f.svc.setTaskStatus(ctx, f.root.ID, f.task.ID, StatusFail, "task_failed", "测试没过", true)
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
	rows := completionSystemRows(t, f, "completion-verifier-unavailable:")
	if len(rows) != 1 {
		t.Fatalf("unavailable rows = %d, want 1", len(rows))
	}
	body := rows[0].Body
	if strings.Contains(body, "需要你确认") {
		t.Fatalf("verifier failure is framed as a user decision: %q", body)
	}
	if !strings.Contains(body, "系统故障") && !strings.Contains(body, "复核不可用") {
		t.Fatalf("verifier failure body = %q, want explicit system failure", body)
	}
}
