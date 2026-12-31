package mindfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #308 返修：分级必须绑定真实交付。声明全为文档不代表交付全为文档；产物必须
// 在绑定提交中受控；failed 复核要区分实质问题与工具限制；原文缺失或解析失败
// 不得默认降级；登记与执行之间提交变化必须重新核实。

// 反例①：实际交付含代码（单提交、多提交、合并入码），合同只声明文档、登记只
// 列文档时，不得凭声明降级——完整变更范围混合即保持严格。
func TestProjectCloseoutTieredActualRangeMixed(t *testing.T) {
	t.Run("code_commit", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredGitCommit(t, f.store.root.RootPath, "main.go", "package main\n")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("mixed delivery downgraded on declarations alone: %v", err)
		}
	})
	t.Run("multi_commit_code", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredGitCommit(t, f.store.root.RootPath, "notes.md", "# 交付说明（修订）\n")
		tieredGitCommit(t, f.store.root.RootPath, "deploy.sh", "#!/bin/sh\n")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("multi-commit mixed delivery downgraded: %v", err)
		}
	})
	t.Run("merged_code_branch", func(t *testing.T) {
		f := newTieredCloseout(t)
		dir := f.store.root.RootPath
		c := exec.Command("git", "-C", dir, "checkout", "-b", "code-side")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("branch: %v %s", err, out)
		}
		tieredGitCommit(t, dir, "helper.go", "package helper\n")
		c = exec.Command("git", "-C", dir, "checkout", "task-delivery")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("checkout: %v %s", err, out)
		}
		c = exec.Command("git", "-C", dir, "merge", "code-side", "-m", "merge code side")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("merge: %v %s", err, out)
		}
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("merged code delivery downgraded: %v", err)
		}
	})
	t.Run("baseline_unconfirmable", func(t *testing.T) {
		// 单分支新仓库没有外部参照，分叉点不可确认：不得降级。
		f := newLCCloseout(t)
		tieredGitSingleBranch(t, f.store.root.RootPath)
		tieredOriginEvent(t, f.store, f.tasks["task-a"], "evt-tier-nobase", "整理并交付文档说明")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("unconfirmable baseline downgraded: %v", err)
		}
	})
}

// tieredGitSingleBranch 造无分叉参照的单分支仓库：基线不可确认。
func tieredGitSingleBranch(t *testing.T, dir string) {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init")
	git("config", "user.name", "tiered-test")
	git("config", "user.email", "tiered@example.invalid")
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!/.gitignore\n!/notes.md\n"), 0600), "ignore")
	must(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# 交付说明\n"), 0600), "notes")
	git("add", ".gitignore", "notes.md")
	git("commit", "-m", "docs delivery")
}

// 反例②：被 Git 忽略且未入库的文档不能充当交付；产物必须在绑定提交中受控。
func TestProjectCloseoutTieredIgnoredUntrackedArtifact(t *testing.T) {
	f := newTieredCloseout(t)
	must(t, os.WriteFile(filepath.Join(f.store.root.RootPath, "secret.md"), []byte("# 未入库文档\n"), 0600), "ignored doc")
	ctx := context.Background()
	args := tieredArgs(f.tasks["task-a"], "run-closeout", AcceptanceItemInput{Text: "未入库", EvidenceClass: AcceptanceArtifact, EvidenceRef: "secret.md"})
	_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
	if err == nil || strings.Contains(err.Error(), "independent review required") {
		t.Fatalf("ignored untracked doc served as delivery: %v", err)
	}
	if !strings.Contains(err.Error(), "not committed") {
		t.Fatalf("expected committed-artifact rejection, got: %v", err)
	}
	// 已跟踪但内容与提交不一致（工作区改动未提交）同样阻断。
	must(t, os.WriteFile(filepath.Join(f.store.root.RootPath, "notes.md"), []byte("# 交付说明（改动未提交）\n"), 0600), "dirty doc")
	args = tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
	_, _, _, err = checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
	if err == nil || !strings.Contains(err.Error(), "not committed") {
		t.Fatalf("dirty delivery must block: %v", err)
	}
}

// 反例③：failed 复核区分实质问题与工具限制。复核列出的具体缺口是实质问题，
// 不能凭负责人核实直接完成；只有工具限制/未完成且记录了原因时才可补证核实；
// 失败原因无记录时不得默认可降级。保留原复核，不盲目复试。
func TestProjectCloseoutTieredFailedReviewFindings(t *testing.T) {
	t.Run("findings_block", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredReviewRow(t, f, "review-gap", f.tasks["task-a"], "run-closeout", "failed", 1, `["缺少绑定当前提交的验证数据"]`, "review did not pass")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("substantive review findings bypassed by owner verification: %v", err)
		}
	})
	t.Run("no_recorded_reason_blocks", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredReviewRow(t, f, "review-noise", f.tasks["task-a"], "run-closeout", "failed", 1, "[]", "")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("unexplained failed review must not default to downgrade: %v", err)
		}
	})
}

// 原始要求缺失或解析失败时不得默认可降级。
func TestProjectCloseoutTieredMissingOriginBlocks(t *testing.T) {
	t.Run("origin_missing", func(t *testing.T) {
		f := newLCCloseout(t)
		tieredGitDocs(t, f.store.root.RootPath)
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("missing task origin downgraded: %v", err)
		}
	})
	t.Run("origin_unparseable", func(t *testing.T) {
		f := newLCCloseout(t)
		tieredGitDocs(t, f.store.root.RootPath)
		_, err := f.store.db.ExecContext(context.Background(),
			`INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?,'task_created','{broken',?)`,
			"evt-tier-broken", f.tasks["task-a"], "2026-12-28T00:00:00Z")
		must(t, err, "insert broken origin")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
		_, _, _, err = checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("unparseable task origin downgraded: %v", err)
		}
	})
}

// 登记与执行之间绑定提交：提交变化后 stamp 失配，审批作废重新核实，不能只凭
// tier-routine 标记放行。
func TestProjectCloseoutTieredCommitBinding(t *testing.T) {
	f := newTieredCloseout(t)
	ctx := context.Background()
	_, _, stamp1, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem()))
	must(t, err, "precheck")
	if !strings.Contains(stamp1, ":tier-routine:") {
		t.Fatalf("routine stamp missing tier marker: %s", stamp1)
	}
	tieredGitCommit(t, f.store.root.RootPath, "notes.md", "# 交付说明（新提交）\n")
	_, _, stamp2, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem()))
	must(t, err, "recheck")
	if stamp1 == stamp2 {
		t.Fatalf("commit change not reflected in stamp: %s", stamp1)
	}
	// 集成层：申请后交付提交变化，审批执行必须冲突而不是放行。
	a := f.request(t, "record_acceptance", lcEvidence("notes.md"), true)
	tieredGitCommit(t, f.store.root.RootPath, "report.md", "# 验证报告（新提交）\n")
	claimed := claimResume(t, f.life, a)
	if _, err := f.svc.ResumeApprovedProjectAction(context.Background(), claimed); err == nil {
		t.Fatal("commit change between approval and execution not re-verified")
	}
}
