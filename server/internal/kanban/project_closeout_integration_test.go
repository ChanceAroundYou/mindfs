package kanban

import (
	"os/exec"
	"strings"
	"testing"
)

func TestProjectRoutineRecoveryAndVersion(t *testing.T) {
	f := newTieredCloseout(t)
	ctx, id := t.Context(), f.tasks["task-a"]
	f.approve(t, f.request(t, "record_acceptance", lcEvidence("notes.md"), true))
	check := func(want string) {
		t.Helper()
		v := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id)
		if v == nil || v.State != want || !v.ReviewAbsent || v.ActionID != "" {
			t.Errorf("recovery=%+v want %s", v, want)
		}
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "complete_task", projectCloseoutArgs{TaskID: id, RunID: f.runID})
		if (err == nil) != (want == "ready") {
			t.Errorf("precheck=%v want %s", err, want)
		}
	}
	check("ready")
	tieredGitCommit(t, f.store.root.RootPath, "notes.md", "# 交付变化\n")
	check("review_stale")
	f.approve(t, f.request(t, "record_acceptance", lcEvidence("notes.md"), true))
	check("ready")
}

func TestProjectRoutineGuard(t *testing.T) {
	for _, tc := range []struct{ name, origin, reason string }{
		{"empty_request", "  ", ""},
		{"explicit", "请再找一个独立模型复核", ""},
		{"high_risk", "整理交付并部署上线", ""},
		{"security_review", "Please require a security review before completion.", ""},
		{"security_audit", "Require SECURITY-AUDIT sign off", ""},
		{"cn_security", "请对报告做安全审查", ""},
		{"cn_security_review", "信息安全评审后再交付", ""},
		{"peer_review", "Require peer-review of notes", ""},
		{"review_required", "Manual review required before delivery", ""},
		{"explicit_request", "Please review the document before closing", ""},
		{"passive_request", "Review is required for this report", ""},
		{"mandatory_request", "You must review this document", ""},
		{"third_party", "Require third-party approval", ""},
		{"negative", "", "review did not pass"},
		{"unclassified", "", "review failed: repository mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTieredCloseout(t)
			id := f.tasks["task-a"]
			if tc.reason != "" {
				tieredReviewRow(t, f, "failed", id, f.runID, "failed", 1, "[]", tc.reason)
			} else {
				tieredReviewDemand(t, f, tc.origin)
			}
			_, _, _, err := checkProjectCloseout(t.Context(), f.svc, f.store, f.rootID, "record_acceptance", tieredArgs(id, f.runID, tieredDocItem()))
			if err == nil || !strings.Contains(err.Error(), "independent review required") {
				t.Fatalf("unexpected gate: %v", err)
			}
		})
	}
}

func TestProjectRoutineDeletedCode(t *testing.T) {
	f := newTieredCloseout(t)
	repo := f.store.root.RootPath
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", err, out)
		}
	}
	git("checkout", "-b", "base-with-code", "HEAD^")
	tieredGitCommit(t, repo, "main.go", "package main\n")
	git("checkout", "-b", "delivery")
	git("rm", "main.go")
	tieredGitCommit(t, repo, "notes.md", "# 说明\n")
	baseline, err := CaptureProjectDeliveryBaseline(t.Context(), repo)
	must(t, err, "capture")
	ok, err := projectRoutineDeliveryDocsOnly(t.Context(), repo, "base-with-code", baseline.Commit)
	if err != nil || ok {
		t.Fatalf("code deletion downgraded: %v %v", ok, err)
	}
}

func TestProjectRoutineToolErrorPreservesRejection(t *testing.T) {
	f := newTieredCloseout(t)
	id := f.tasks["task-a"]
	tieredReviewRow(t, f, "rejected", id, f.runID, "failed", 1, `["missing requested section"]`, "review did not pass")
	tieredReviewRow(t, f, "timeout", id, f.runID, "failed", 1, "[]", "context deadline exceeded")
	_, _, _, err := checkProjectCloseout(t.Context(), f.svc, f.store, f.rootID, "record_acceptance", tieredArgs(id, f.runID, tieredDocItem()))
	if err == nil || !strings.Contains(err.Error(), "independent review required") {
		t.Fatalf("prior rejection ignored: %v", err)
	}
}
