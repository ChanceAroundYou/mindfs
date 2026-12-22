package kanban

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 这一组钉住收尾证据门上的四个结构性假阴性/自相矛盾。它们共同的表现都是
// 「任务被拦住，但拦的理由不成立或说不清」。
//
// 1. 复核跑不起来时验收项文案不改（本机 4 条 blocked 行、6 个项停在「等待」）。
// 2. 已 completed 的记录被新一轮声明拉回 verifying（库里出现 verdict=pass +
//    status=blocked 的矛盾行）。
// 3. 复核结算把补做预算清零（blocked 行 repairs_used 只有 0/1/2）。
// 4. 只有 Loop 行的节点：证据侧说「没跑过」，补做侧说「跑得失败」。

// TestVerifierUnavailableRewritesWaitingAcceptance 复核根本没跑起来时，
// evidence_class=independent_verification 的项不能停在「等待独立复核结论」。
func TestVerifierUnavailableRewritesWaitingAcceptance(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	registerAcceptance(t, f, f.run.ID, []AcceptanceItemInput{
		{NodeID: "build", Text: "报告写完了", EvidenceClass: AcceptanceIndependentVerification},
	})
	insertVerifierDecision(t, f, "dec-verify-gone", "好了")

	// 没有 router agent：复核必然跑不起来，走 turnErr 分支。
	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-verify-gone"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}
	report := f.completionReport(t)
	item := acceptanceItem(t, report)
	if item.Detail == "等待独立复核结论" || strings.Contains(item.Detail, "等待") {
		t.Fatalf("detail still says 等待 while no verifier ran: %q", item.Detail)
	}
	if !strings.Contains(item.Detail, "复核没能跑起来") {
		t.Fatalf("detail = %q, want it to say the verifier never ran", item.Detail)
	}
}

// TestCompletedCompletionIsNotReopenedByLaterClaim 任务已经收尾后，新一轮完成
// 声明不能把记录从 completed 拉回 verifying。
func TestCompletedCompletionIsNotReopenedByLaterClaim(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
	decision := insertVerifierDecision(t, f, "dec-late-claim", "再做一次")

	report := CompletionReport{Passed: true, Items: []CompletionItemStatus{{ID: "x", Pass: true, Detail: "ok"}}}
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID: f.task.ID, RunID: f.run.ID, Status: CompletionStatusCompleted,
		VerifierKey: "an-earlier-key", VerifierVerdict: CompletionVerdictPass, DecisionID: "dec-earlier",
	}), "UpsertTaskCompletion")

	if err := f.svc.beginCompletionVerification(ctx, f.store, f.task, f.run, report, decision, "再做一次"); err != nil {
		t.Fatalf("beginCompletionVerification: %v", err)
	}
	if got := completionRecord(t, f).Status; got != CompletionStatusCompleted {
		t.Fatalf("status = %q, want completed to survive a later claim", got)
	}
	if notices := completionNoticeEvents(t, f, "completion-already-settled:"); len(notices) != 1 {
		t.Fatalf("already-settled notices = %d, want 1", len(notices))
	}
}

// TestVerifierSettleKeepsRepairBudget 复核结算必须带上已有补做次数，否则预算
// 每轮清零，「补做超限」在复核路径上不可达。
func TestVerifierSettleKeepsRepairBudget(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	agent := &verifierAgent{reply: `{"verdict":"fail","findings":["产物里没有那一行"]}`}
	f.svc.SetRouterAgent(agent)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeCoordinate, Agent: "claude", Model: "sonnet"})
	insertVerifierDecision(t, f, "dec-budget", "好了")

	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID: f.task.ID, RunID: f.run.ID, Status: CompletionStatusVerifying, RepairsUsed: 2,
	}), "UpsertTaskCompletion")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-budget"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}
	// 预算已经用满（默认上限 2）：这一轮驳回必须落到「超限」上。结算把预算清零时，
	// 这里只会记成第 1 次补做，于是 completion_blocked 每轮照发、永远不超限。
	if got := completionRecord(t, f).RepairsUsed; got != 3 {
		t.Fatalf("repairs_used = %d, want 3：结算不能把补做预算清零", got)
	}
	if notices := completionNoticeEvents(t, f, "completion-exhausted:"); len(notices) != 1 {
		t.Fatalf("exhausted notices = %d, want 1", len(notices))
	}
}

// TestLoopOnlyNodeHasRealEvidenceVerdict 只有 Loop 行的节点：node_done 不能再
// 恒报「还没有任何一次尝试」。
func TestLoopOnlyNodeHasRealEvidenceVerdict(t *testing.T) {
	ctx := context.Background()
	contract := &CompletionContract{Requirements: []CompletionRequirement{
		{ID: "built", Kind: CompletionKindNodeDone, NodeID: "build"},
	}}
	f := newCompletionFixture(t, contract)
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{
		ID: "run-c-build-loop-1", RunID: f.run.ID, NodeID: "build",
		LoopPath: "/loop", Iteration: 1, Status: RunflowNodeSuccess,
		Output: map[string]any{"outcome": "done"},
	}), "UpsertRunflowNode")

	report := f.evaluate(t)
	item := completionItem(t, report, "built")
	if strings.Contains(item.Detail, "还没有任何一次尝试") {
		t.Fatalf("loop row ignored: %q", item.Detail)
	}
	if !item.Pass {
		t.Fatalf("loop-backed node should be judged on its own row: %+v", item)
	}

	// 补做事件仍然只认顶层行：router_resume_node 不接受 Loop 行，列出来只会
	// 让模型调一个必然应用失败的动作。
	if nodes := supervisionEvidenceFailedNodes(ctx, f.store, f.run, report); len(nodes) != 0 {
		t.Fatalf("supervision offered loop-backed nodes: %+v", nodes)
	}
}

// TestSuffixArtifactIsAdoptedWhenUnique 登记成后缀路径的产物，在唯一命中时按
// 真实路径采纳；详情标出「后缀唯一命中」以便事后核对。
func TestSuffixArtifactIsAdoptedWhenUnique(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "server", "internal", "preferences")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "store.go"), []byte("package preferences\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	initGitRepo(t, root)

	f := newCompletionFixtureAt(t, root, nil)
	registerAcceptance(t, f, f.run.ID, []AcceptanceItemInput{
		{NodeID: "build", Text: "偏好存储改完了", EvidenceClass: AcceptanceArtifact,
			EvidenceRef: "preferences/store.go"},
	})

	report := f.evaluate(t)
	item := acceptanceItem(t, report)
	if !item.Pass {
		t.Fatalf("uniquely-suffixed artifact must count: %q", item.Detail)
	}
	if !strings.Contains(item.Detail, "后缀唯一命中") {
		t.Fatalf("detail must record that the path was resolved by suffix: %q", item.Detail)
	}
}

// TestSuffixArtifactStaysMissingWhenAmbiguous 后缀命中多个根里的文件时不猜，
// 照常判不存在，并把试过的根写出来让登记方改成完整路径。
func TestSuffixArtifactStaysMissingWhenAmbiguous(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, ".worktree", "task-1")
	for _, dir := range []string{filepath.Join(root, "server", "internal"), worktree} {
		if err := os.MkdirAll(filepath.Join(dir, "preferences"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "preferences", "store.go"), []byte("package preferences\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	initGitRepo(t, root)

	f := newCompletionFixtureAt(t, root, nil)
	// 两个允许根：项目根 + 项目工作树。
	roots, err := completionWorkspaceRoots(context.Background(), f.svc, f.store, f.task, nil, nil, "")
	if err != nil {
		t.Fatalf("completionWorkspaceRoots: %v", err)
	}
	roots.add(worktree, "项目工作树")

	registerAcceptance(t, f, f.run.ID, []AcceptanceItemInput{
		{NodeID: "build", Text: "偏好存储改完了", EvidenceClass: AcceptanceArtifact,
			EvidenceRef: "preferences/store.go"},
	})
	if _, ok := completionUniqueSuffixMatch(roots, "preferences/store.go"); ok {
		t.Fatal("ambiguous suffix must not be adopted")
	}
	detail := acceptanceMissingArtifactDetail(roots, "preferences/store.go", roots.source, filepath.Join(roots.primary, "preferences/store.go"))
	if !strings.Contains(detail, "已试过的根") {
		t.Fatalf("detail must list the tried roots: %q", detail)
	}
}

func registerAcceptance(t *testing.T, f *completionFixture, runID string, items []AcceptanceItemInput) {
	t.Helper()
	normalized, err := normalizeAcceptanceItems(items)
	must(t, err, "normalizeAcceptanceItems")
	if _, err := f.store.ReplaceAcceptanceItems(context.Background(), f.task.ID, runID, normalized); err != nil {
		t.Fatalf("ReplaceAcceptanceItems: %v", err)
	}
}

func initGitRepo(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
		{"add", "-A"},
		{"commit", "-qm", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func (f *completionFixture) completionReport(t *testing.T) CompletionReport {
	t.Helper()
	completion := completionRecord(t, f)
	var report CompletionReport
	if err := json.Unmarshal([]byte(completion.ReportJSON), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	return report
}

func acceptanceItem(t *testing.T, report CompletionReport) CompletionItemStatus {
	t.Helper()
	for _, item := range report.Items {
		if item.Source == "acceptance" {
			return item
		}
	}
	t.Fatalf("report has no acceptance item: %+v", report.Items)
	return CompletionItemStatus{}
}
