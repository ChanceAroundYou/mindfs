package mindfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func verifyGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git: %v %s", err, out)
	}
	return string(out)
}
func TestProjectVerifySnapshot(t *testing.T) {
	repo := t.TempDir()
	verifyGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	verifyGit(t, repo, "add", "tracked")
	verifyGit(t, repo, "commit", "-qm", "first")
	commit := verifyGit(t, repo, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "private"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := projectVerifySnapshot(context.Background(), repo, commit[:len(commit)-1], dest); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "tracked"))
	if err != nil || string(b) != "first\n" {
		t.Fatalf("tracked %q %v", b, err)
	}
	if _, err = os.Stat(filepath.Join(dest, "private")); !os.IsNotExist(err) {
		t.Fatal("private file exported")
	}
	if err = os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("tracked export-ignore\n"), 0600); err != nil {
		t.Fatal(err)
	}
	verifyGit(t, repo, "add", ".gitattributes")
	verifyGit(t, repo, "commit", "-qm", "attributes")
	attrDest := t.TempDir()
	if err = projectVerifySnapshot(context.Background(), repo, "HEAD", attrDest); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(attrDest, "tracked")); err != nil {
		t.Fatal("attributes altered snapshot", err)
	}
	verifyGit(t, repo, "rm", "-q", ".gitattributes")
	verifyGit(t, repo, "commit", "-qm", "remove attributes")
	if err = os.Symlink("/etc/passwd", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	verifyGit(t, repo, "add", "link")
	verifyGit(t, repo, "commit", "-qm", "link")
	if err = projectVerifySnapshot(context.Background(), repo, "HEAD", t.TempDir()); err == nil {
		t.Fatal("symlink accepted")
	}
}
func TestProjectVerifyBwrapGitDiff(t *testing.T) {
	if _, err := os.Stat("/usr/bin/bwrap"); err != nil {
		t.Skip("bwrap unavailable")
	}
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	if err := os.Mkdir(a, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(b, 0700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a, "file"), []byte("a\n"), 0600)
	os.WriteFile(filepath.Join(b, "file"), []byte("b\n"), 0600)
	run := func() error {
		cmd := exec.Command("/usr/bin/bwrap", "--unshare-all", "--die-with-parent", "--ro-bind", "/usr", "/usr", "--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--dev", "/dev", "--tmpfs", "/tmp", "--ro-bind", a, "/a", "--ro-bind", b, "/b", "--clearenv", "--setenv", "HOME", "/tmp", "/usr/bin/git", "diff", "--no-index", "--check", "--", "/a", "/b")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("sandbox output: %s", out)
		}
		return err
	}
	if err := run(); err == nil {
		t.Fatal("expected git diff exit for differing files")
	}
	os.WriteFile(filepath.Join(b, "file"), []byte("b \n"), 0600)
	if err := run(); err == nil {
		t.Fatal("whitespace failure not detected")
	}
}
