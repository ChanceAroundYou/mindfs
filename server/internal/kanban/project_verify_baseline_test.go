package kanban

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestProjectVerifyExplicitSource(t *testing.T) {
	store, run := newRunGraphEditFixture(t, wfDef(wfNode("a", NodeKindAgent)))
	ctx := t.Context()
	repo := store.root.RootPath
	verifyGit(t, repo, "init", "-q", "-b", "main")
	commit := func(value string) string {
		must(t, os.WriteFile(filepath.Join(repo, "index.html"), []byte(value), 0600), "write")
		verifyGit(t, repo, "add", "-f", "index.html")
		verifyGit(t, repo, "commit", "-qm", value)
		return strings.TrimSpace(verifyGit(t, repo, "rev-parse", "HEAD"))
	}
	main := commit("base")
	verifyGit(t, repo, "checkout", "-qb", "other")
	other := commit("other")
	task, err := store.GetTask(ctx, run.TaskID)
	must(t, err, "task")
	id, err := projectVerifyResolve(ctx, store, task, run, "main-go-test", "")
	if err != nil || id.Commit != main || id.Branch != "main" {
		t.Fatalf("main must not follow checkout %s: %+v %v", other, id, err)
	}

	old := id
	old.Source = ""
	if old.stamp() != id.stamp() {
		t.Fatal("legacy main approval invalidated")
	}
	old.Branch = "other"
	if old.stamp() == id.stamp() {
		t.Fatal("other branch approval reused")
	}
	for _, invalid := range []string{main[:8], "HEAD~1", "--help", strings.Repeat("a", 40), strings.TrimSpace(verifyGit(t, repo, "rev-parse", "HEAD^{tree}"))} {
		if _, err = projectVerifyResolve(ctx, store, task, run, "browser", invalid); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if (projectManagement{Op: "merge", Baseline: "main"}).validate() == nil || (projectManagement{Op: "verify", Check: "main-go-test", Baseline: other}).validate() == nil {
		t.Fatal("unexpected source accepted")
	}
	oldStamp, err := projectVerifyStamp(ctx, store, task, run, "browser", "main")
	must(t, err, "bind main")
	verifyGit(t, repo, "branch", "-f", "main", other)
	if _, err = runProjectVerification(ctx, store, task, run, "browser", "main", oldStamp); err == nil || err.Error() != "verification stamp changed" {
		t.Fatalf("drift: %v", err)
	}
	explicit, err := projectVerifyStamp(ctx, store, task, run, "browser", main)
	must(t, err, "bind commit")
	if explicit == oldStamp {
		t.Fatal("source label missing from stamp")
	}
	verifyGit(t, repo, "replace", main, other)
	result, err := runProjectVerification(ctx, store, task, run, "browser", main, explicit)
	if err != nil || result["baseline"] != main || result["commit"] != main {
		t.Fatalf("wrong result: %v %v", result, err)
	}
	out := t.TempDir()
	must(t, projectVerifySnapshot(ctx, repo, main, out), "snapshot")
	b, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil || string(b) != "base" {
		t.Fatal("Git replacement applied")
	}
}

func TestProjectVerifyBuildRevision(t *testing.T) {
	rev := strings.Repeat("a", 40)
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: "false"}}}
	if projectBuiltRevision(info) != rev {
		t.Fatal("clean metadata rejected")
	}
	for _, dirty := range []string{"true", ""} {
		info.Settings[2].Value = dirty
		if projectBuiltRevision(info) != "" {
			t.Fatal("unverified metadata trusted")
		}
	}
}

func TestProjectVerifySourceThroughApproval(t *testing.T) {
	f := newLCCloseout(t)
	dir := f.store.root.RootPath
	verifyGit(t, dir, "init", "-q", "-b", "main")
	verifyGit(t, dir, "commit", "-qm", "parent", "--allow-empty")
	must(t, os.WriteFile(filepath.Join(dir, "checked.txt"), []byte("clean\n"), 0600), "tracked")
	verifyGit(t, dir, "add", "-f", "checked.txt")
	verifyGit(t, dir, "commit", "-qm", "selected")
	commit := strings.TrimSpace(verifyGit(t, dir, "rev-parse", "HEAD"))
	verifyGit(t, dir, "checkout", "-qb", "candidate")
	verifyGit(t, dir, "commit", "-qm", "candidate", "--allow-empty")
	a := f.request(t, "manage", manageFields(map[string]any{"op": "verify", "check": "git-diff-check", "baseline": "main"}), true)
	f.approve(t, a)
	out := map[string]any{}
	must(t, projectOperations(t.Context(), f.store, a.TaskID, a.UserID, 0, out), "receipt")
	got := out["items"].([]map[string]any)[0]["receipt"].(map[string]any)["result"].(map[string]any)
	if got["commit"] != commit || got["baseline"] != "main" || got["branch"] != "main" {
		t.Fatalf("verification did not use main: %v", got)
	}
}
