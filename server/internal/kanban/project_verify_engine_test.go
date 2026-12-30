package kanban

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func verifyOutputHasLinePrefix(output string, prefix ...string) bool {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= len(prefix) && slices.Equal(fields[:len(prefix)], prefix) {
			return true
		}
	}
	return false
}

func TestProjectVerificationGoAndStamp(t *testing.T) {
	store, run := newRunGraphEditFixture(t, wfDef(wfNode("a", NodeKindAgent)))
	repo := store.root.RootPath
	verifyGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.test/check\n\ngo 1.25\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(repo, "hello.go")
	if err := os.WriteFile(source, []byte("package check\n\nfunc Hello() string { return \"hello\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "index.html"), []byte("<html><body>hello</body></html>"), 0600); err != nil {
		t.Fatal(err)
	}
	verifyGit(t, repo, "add", "-f", ".gitignore", "go.mod", "hello.go", "index.html")
	verifyGit(t, repo, "commit", "-qm", "base")
	task, err := store.GetTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := projectVerifyStamp(context.Background(), store, task, run, "go-test", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stamp, repo) {
		t.Fatal("stamp exposes path")
	}
	result, err := runProjectVerification(context.Background(), store, task, run, "go-test", "", stamp)
	if err != nil || result["passed"] != true || result["exit_code"] != 0 || result["dependency_mode"] != "offline_empty_cache" || result["timed_out"] == true {
		t.Fatalf("go test: %v %v", result, err)
	}
	firstOutput, ok := result["output"].(string)
	if !ok || !verifyOutputHasLinePrefix(firstOutput, "?", "example.test/check", "[no", "test", "files]") {
		t.Fatalf("go test did not identify the ordinary package: %v", result)
	}
	branch := strings.TrimSpace(verifyGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD"))
	if result["branch"] != branch || result["worktree"] != "project-root" || result["commit"] == "" || result["started_at"] == "" || result["finished_at"] == "" || result["truncated"] != false {
		t.Fatalf("missing receipt: %v", result)
	}
	if os.Getenv("MINDFS_TEST_PROJECT_BROWSER") == "1" {
		bs, e := projectVerifyStamp(context.Background(), store, task, run, "browser", "")
		if e != nil {
			t.Fatal(e)
		}
		br, e := runProjectVerification(context.Background(), store, task, run, "browser", "", bs)
		if e != nil || br["branch"] != branch || br["commit"] != result["commit"] || br["worktree"] != "project-root" || br["finished_at"] == "" {
			t.Fatalf("browser receipt: %v %v", br, e)
		}
	}
	testSource := filepath.Join(repo, "hello_test.go")
	// Keep both cold starts real; the second combines a passing subpackage with a failing root package.
	if err = os.WriteFile(testSource, []byte("package check\nimport \"testing\"\nfunc TestBad(t *testing.T) { t.Fatal(\"token=abcdefghijklmnop\") }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	subpkg := filepath.Join(repo, "subok")
	if err = os.MkdirAll(subpkg, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(subpkg, "sub_test.go"), []byte("package subok\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	verifyGit(t, repo, "add", "-f", "hello.go", "hello_test.go", "subok/sub_test.go")
	verifyGit(t, repo, "commit", "-qm", "fail")
	if _, err = runProjectVerification(context.Background(), store, task, run, "go-test", "", stamp); err == nil || err.Error() != "verification stamp changed" {
		t.Fatalf("old stamp error = %v", err)
	}
	stamp, err = projectVerifyStamp(context.Background(), store, task, run, "go-test", "")
	if err != nil {
		t.Fatal(err)
	}
	result, err = runProjectVerification(context.Background(), store, task, run, "go-test", "", stamp)
	exitCode, hasExitCode := result["exit_code"].(int)
	if err != nil || result["passed"] != false || !hasExitCode || exitCode <= 0 || result["dependency_mode"] != "offline_empty_cache" || result["timed_out"] == true {
		t.Fatalf("failed go test: %v %v", result, err)
	}
	failedOutput, ok := result["output"].(string)
	if !ok || strings.Contains(failedOutput, "abcdefghijklmnop") || result["redacted"] != true {
		t.Fatalf("secret was not redacted: %v", result)
	}
	if !verifyOutputHasLinePrefix(failedOutput, "ok", "example.test/check/subok") ||
		!verifyOutputHasLinePrefix(failedOutput, "FAIL", "example.test/check") ||
		!verifyOutputHasLinePrefix(failedOutput, "---", "FAIL:", "TestBad") {
		t.Fatalf("missing expected package and test failure output: %v", result)
	}
	diffStamp, e := projectVerifyStamp(context.Background(), store, task, run, "git-diff-check", "")
	if e != nil {
		t.Fatal(e)
	}
	diff, e := runProjectVerification(context.Background(), store, task, run, "git-diff-check", "", diffStamp)
	if e != nil || diff["passed"] != true || diff["base_commit"] == "" || diff["scope"] == "" {
		t.Fatalf("diff receipt: %v %v", diff, e)
	}
}
func TestVerifyOutputTruncates(t *testing.T) {
	w := &verifyOutput{}
	_, _ = w.Write([]byte(strings.Repeat("x", 32769)))
	if !w.truncated || w.b.Len() != 32768 {
		t.Fatal("missing output truncation")
	}
}

func TestProjectVerifyRedactsPartialPEM(t *testing.T) {
	out, redacted := projectVerifyRedactOutput("hello\n-----BEGIN PRIVATE KEY-----\nsecret\n")
	if !redacted || strings.Contains(out, "secret") {
		t.Fatalf("partial PEM leaked: %q", out)
	}
}
