package mindfs

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

var closeoutGitFixtures struct {
	once        sync.Once
	docs, owner fstest.MapFS
	err         error
}

// Build both immutable snapshots once; only their bytes survive the temporary repository.
func buildCloseoutGitFixtures() (docs, owner fstest.MapFS, err error) {
	tmp, err := os.MkdirTemp("", "mindfs-closeout-git-")
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if e := os.RemoveAll(tmp); err == nil {
			err = e
		}
	}()
	dir, template := filepath.Join(tmp, "repo"), filepath.Join(tmp, "template")
	for _, path := range []string{dir, template} {
		if err = os.Mkdir(path, 0700); err != nil {
			return nil, nil, err
		}
	}
	git := func(args ...string) {
		if err != nil {
			return
		}
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "GIT_") && !strings.HasPrefix(env, "HOME=") && !strings.HasPrefix(env, "XDG_CONFIG_HOME=") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		cmd.Env = append(cmd.Env, "HOME="+tmp, "XDG_CONFIG_HOME="+tmp, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(tmp, "missing-config"), "GIT_TERMINAL_PROMPT=0")
		if out, e := cmd.CombinedOutput(); e != nil {
			err = fmt.Errorf("git %v: %w: %s", args, e, out)
		}
	}
	write := func(name, content string) {
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0600)
		}
	}
	git("init", "-q", "--template="+template)
	git("symbolic-ref", "HEAD", "refs/heads/main")
	git("config", "user.name", "tiered-test")
	git("config", "user.email", "tiered@example.invalid")
	git("config", "core.autocrlf", "false")
	git("config", "commit.gpgsign", "false")
	git("config", "core.hooksPath", "no-hooks")
	write(".gitignore", "/*\n!/.gitignore\n!/notes.md\n!/report.md\n!/main.go\n!/deploy.sh\n!/helper.go\n")
	git("add", ".gitignore")
	git("commit", "-m", "baseline")
	git("checkout", "-b", "task-delivery")
	write("notes.md", "# 交付说明\n")
	write("report.md", "# 验证报告\n")
	git("add", "notes.md", "report.md")
	git("commit", "-m", "docs delivery")
	if err == nil {
		docs, err = captureCloseoutGitFixture(dir)
	}
	write("main.go", "package labels\nfunc Label() string { return \"blue\" }\n")
	git("add", "main.go")
	git("commit", "-m", "delivery: main.go")
	write("report.md", "go test ./labels -run TestLabel\nPASS TestLabel (blue)\n")
	git("add", "report.md")
	git("commit", "-m", "delivery: report.md")
	if err == nil {
		owner, err = captureCloseoutGitFixture(dir)
	}
	return docs, owner, err
}

func captureCloseoutGitFixture(dir string) (fstest.MapFS, error) {
	files := fstest.MapFS{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected template entry: %s", path)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = &fstest.MapFile{Data: data, Mode: info.Mode().Perm()}
		return nil
	})
	return files, err
}

func copyCloseoutGitFixture(t *testing.T, dir string, owner bool) {
	t.Helper()
	closeoutGitFixtures.once.Do(func() {
		closeoutGitFixtures.docs, closeoutGitFixtures.owner, closeoutGitFixtures.err = buildCloseoutGitFixtures()
	})
	if closeoutGitFixtures.err != nil {
		t.Fatal(closeoutGitFixtures.err)
	}
	files := closeoutGitFixtures.docs
	if owner {
		files = closeoutGitFixtures.owner
	}
	if err := restoreCloseoutGitFixture(dir, files); err != nil {
		t.Fatal(err)
	}
}

func restoreCloseoutGitFixture(dir string, files fstest.MapFS) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("fixture destination is not a directory: %s", dir)
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		_, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err == nil {
			return fmt.Errorf("fixture destination already exists: %s", entry.Name())
		}
		if !os.IsNotExist(err) {
			return err
		}
	}
	return os.CopyFS(dir, files)
}

func TestCloseoutGitFixtureCopiesAreIndependent(t *testing.T) {
	for _, owner := range []bool{false, true} {
		name := "docs"
		if owner {
			name = "owner"
		}
		t.Run(name, func(t *testing.T) {
			a, b := t.TempDir(), t.TempDir()
			copyCloseoutGitFixture(t, a, owner)
			copyCloseoutGitFixture(t, b, owner)
			before := gitForTest(t, b, "rev-parse", "HEAD")
			original, err := os.ReadFile(filepath.Join(b, "notes.md"))
			must(t, err, "read notes")
			gitForTest(t, a, "checkout", "-b", "fixture-independent")
			tieredGitCommit(t, a, "notes.md", "changed in a\n")
			if got := gitForTest(t, b, "rev-parse", "HEAD"); got != before {
				t.Fatalf("other HEAD changed: %s -> %s", before, got)
			}
			if got := strings.TrimSpace(gitForTest(t, b, "branch", "--show-current")); got != "task-delivery" {
				t.Fatalf("other branch changed: %s", got)
			}
			if got := gitForTest(t, b, "branch", "--list", "fixture-independent"); got != "" {
				t.Fatalf("other repository gained branch: %s", got)
			}
			after, err := os.ReadFile(filepath.Join(b, "notes.md"))
			must(t, err, "read notes after commit")
			if string(after) != string(original) {
				t.Fatal("other working file changed")
			}
		})
	}
}

func TestCloseoutGitFixtureRejectsExistingPaths(t *testing.T) {
	copyCloseoutGitFixture(t, t.TempDir(), false)
	for _, name := range []string{".git", "notes.md"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			must(t, os.WriteFile(filepath.Join(dir, name), []byte("keep"), 0600), "prepare collision")
			if err := restoreCloseoutGitFixture(dir, closeoutGitFixtures.docs); err == nil {
				t.Fatal("expected destination rejection")
			}
			data, err := os.ReadFile(filepath.Join(dir, name))
			must(t, err, "read existing file")
			if string(data) != "keep" {
				t.Fatal("existing file changed")
			}
		})
	}
}
