package kanban

import (
	"context"
	"strings"
	"testing"
)

// 完成摘要只在卡片上呈现一次：成功收尾后 result_summary 是权威展示来源，
// 同一段长摘要不再经由 completion evidence 行挤进 latest_attention。
// 证据本身不迁移、不删除：行还在、正文还带摘要、结构化报告仍可读。
func TestCompleteTaskCardShowsCompletionSummaryOnce(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, &CompletionContract{
		Requirements: []CompletionRequirement{
			{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
		},
	})
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

	summary := "三个文件改完，测试跑过"
	decision := completionDecision(f, "dec-once")
	if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction(summary)); err != nil {
		t.Fatalf("applyCompleteTask: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.ResultSummary != summary {
		t.Fatalf("result_summary = %q, want the completion summary", task.ResultSummary)
	}
	if task.LatestAttention != nil {
		t.Fatalf("latest_attention = %+v, want nil：完成摘要已由 result_summary 呈现，卡片上不能再重复一次", task.LatestAttention)
	}

	// 持久证据原样保留，供详情页与审计读取。
	rows := completionSystemRows(t, f, completionEvidenceIDPrefix+"dec-once")
	if len(rows) != 1 {
		t.Fatalf("evidence rows = %d, want 1", len(rows))
	}
	if !strings.Contains(rows[0].Body, summary) {
		t.Fatalf("evidence body = %q, want the summary preserved for the detail view", rows[0].Body)
	}
	if rows[0].Class != ActivityClassDiagnostic {
		t.Fatalf("evidence class = %q, want %q：证据行只进诊断折叠，不上卡片", rows[0].Class, ActivityClassDiagnostic)
	}

	completion, found, err := f.store.GetTaskCompletion(ctx, f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found {
		t.Fatal("task_completion row missing after a passing completion")
	}
	if !strings.Contains(completion.ReportJSON, `"pass":true`) && !strings.Contains(completion.ReportJSON, `"Passed":true`) {
		t.Fatalf("structured completion report missing: %s", completion.ReportJSON)
	}
}

// 历史完成证据行（class 为空，不会被新代码重写）同样不上默认卡片，
// 但正文、决策绑定与空 class 原样保留，旧任务仍可读取完整数据。
func TestLegacyCompletionEvidenceDoesNotDuplicateCardSummary(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)

	summary := "旧任务的历史摘要"
	legacy := &TaskActivity{
		ID:               completionEvidenceIDPrefix + "dec-legacy",
		TaskID:           f.task.ID,
		RootID:           f.task.RootID,
		Type:             ActivityTypeAttention,
		Author:           "system",
		Role:             "system",
		Status:           ActivityStatusCompleted,
		Severity:         ActivitySeverityInfo,
		Body:             "任务收尾：" + summary,
		RouterDecisionID: "dec-legacy",
	}
	must(t, f.acts.Insert(ctx, legacy), "insert legacy evidence")
	must(t, f.store.UpdateTaskResultSummary(ctx, f.task.ID, summary), "UpdateTaskResultSummary")

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.ResultSummary != summary {
		t.Fatalf("result_summary = %q, want %q", task.ResultSummary, summary)
	}
	if task.LatestAttention != nil {
		t.Fatalf("latest_attention = %+v, want nil：历史证据不再把摘要重复上卡片", task.LatestAttention)
	}

	// 历史证据没有迁移或改写。
	got, err := f.acts.Get(ctx, legacy.ID)
	must(t, err, "Get legacy evidence")
	if got.Body != legacy.Body || got.Class != "" || got.RouterDecisionID != "dec-legacy" {
		t.Fatalf("legacy evidence rewritten: %+v", got)
	}
}

// 重放同一完成决策不新增证据行、不产生第二份摘要入口。
func TestCompleteTaskReplayKeepsSingleSummaryEntry(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, &CompletionContract{
		Requirements: []CompletionRequirement{
			{ID: "build", Label: "构建节点完成", Kind: CompletionKindNodeDone, NodeID: "build"},
		},
	})
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")

	summary := "重放也只出现一次"
	decision := completionDecision(f, "dec-replay")
	for i := 0; i < 2; i++ {
		if err := f.svc.applyCompleteTask(ctx, f.store, f.task, decision, completionAction(summary)); err != nil {
			t.Fatalf("apply #%d: %v", i+1, err)
		}
	}

	if rows := completionSystemRows(t, f, completionEvidenceIDPrefix+"dec-replay"); len(rows) != 1 {
		t.Fatalf("evidence rows = %d, want 1 after replay", len(rows))
	}
	if got := countTaskEvents(t, f, "completed"); got != 1 {
		t.Fatalf("completed events = %d, want 1 after replay", got)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.ResultSummary != summary {
		t.Fatalf("result_summary = %q, want %q", task.ResultSummary, summary)
	}
	if task.LatestAttention != nil {
		t.Fatalf("latest_attention = %+v, want nil after replay", task.LatestAttention)
	}
}

// 完成系统行的 ID 由决策派生：不同决策即使正文完全相同也不合并；同一决策重放仍是一条。
func TestCompletionSystemRowsAreDecisionScopedNotTextMerged(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)

	body := "同一段摘要正文，两个不同决策"
	f.svc.noteCompletionSystemRow(ctx, f.store, f.task, completionEvidenceIDPrefix+"dec-a", body, "dec-a", ActivitySeverityInfo, ActivityClassDiagnostic)
	f.svc.noteCompletionSystemRow(ctx, f.store, f.task, completionEvidenceIDPrefix+"dec-b", body, "dec-b", ActivitySeverityInfo, ActivityClassDiagnostic)
	// 同一 ID 重放不新增。
	f.svc.noteCompletionSystemRow(ctx, f.store, f.task, completionEvidenceIDPrefix+"dec-a", body, "dec-a", ActivitySeverityInfo, ActivityClassDiagnostic)

	rows := completionSystemRows(t, f, completionEvidenceIDPrefix)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2：不同决策的相同正文不能合并", len(rows))
	}
	ids := map[string]bool{}
	for _, row := range rows {
		ids[row.ID] = true
	}
	if !ids[completionEvidenceIDPrefix+"dec-a"] || !ids[completionEvidenceIDPrefix+"dec-b"] {
		t.Fatalf("row ids = %v, want decision-scoped ids", ids)
	}
}
