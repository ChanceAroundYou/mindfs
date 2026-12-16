package kanban

import (
	"os"
	"path/filepath"
	"testing"
)

// 「产物不存在（在 项目根）」的结构性假阴性。
//
// 现场：任务跑在 .worktree/task-N 里，而库里 node_id 与 worktree_path 大面积为空
// （本机 live 库：214 条验收项 188 条无 node_id，373 行 node run 的 worktree_path
// 全空），primary 于是落到项目根。产物明明在 .worktree/task-N 里、也明明在 allowed
// 里，旧实现只拼 primary，于是报「产物不存在」—— 用户说的「莫名其妙拦住」主因。
//
// 相对路径现在按 allowed 逐个试，取第一个真的存在的候选。

func rootsWith(primary, source string, extra ...completionRoot) completionRoots {
	r := completionRoots{primary: primary, source: source}
	r.add(primary, source)
	for _, e := range extra {
		r.add(e.path, e.label)
	}
	return r
}

func TestRelativePathResolvesInWorktreeWhenPrimaryIsProjectRoot(t *testing.T) {
	project := t.TempDir()
	worktree := t.TempDir()
	rel := filepath.Join("worker-output", "report.txt")
	// 产物只在工作树里，项目根里没有 —— 这正是现场形态。
	artifact := filepath.Join(worktree, rel)
	if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(artifact, []byte("done"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	roots := rootsWith(project, "项目根", completionRoot{path: worktree, label: "项目工作树"})
	full, label, err := completionResolvePath(roots, rel, "")
	if err != nil {
		t.Fatalf("completionResolvePath: %v", err)
	}
	if full != artifact {
		t.Fatalf("resolved %q, want %q", full, artifact)
	}
	if label != "项目工作树" {
		t.Fatalf("label = %q, want 项目工作树 so the detail says where the evidence landed", label)
	}
}

func TestPrimaryRootStillWinsWhenItHasTheFile(t *testing.T) {
	project := t.TempDir()
	worktree := t.TempDir()
	rel := "out.txt"
	// 两个根都有同名文件：primary 优先，行为与改造前一致。
	for _, dir := range []string{project, worktree} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(dir), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	roots := rootsWith(project, "项目根", completionRoot{path: worktree, label: "项目工作树"})
	full, label, err := completionResolvePath(roots, rel, "")
	if err != nil {
		t.Fatalf("completionResolvePath: %v", err)
	}
	if full != filepath.Join(project, rel) || label != "项目根" {
		t.Fatalf("resolved (%q, %q), want (%q, 项目根)", full, label, filepath.Join(project, rel))
	}
}

func TestMissingRelativePathStillFailsAndNamesPrimary(t *testing.T) {
	project := t.TempDir()
	worktree := t.TempDir()
	roots := rootsWith(project, "项目根", completionRoot{path: worktree, label: "项目工作树"})
	// 两个根都没有：仍然报不存在，且文案指向 primary —— 多根不是放宽，只是别查错地方。
	full, label, err := completionResolvePath(roots, "nope.txt", "")
	if err != nil {
		t.Fatalf("completionResolvePath returned an error for a merely missing file: %v", err)
	}
	if full != filepath.Join(project, "nope.txt") || label != "项目根" {
		t.Fatalf("resolved (%q, %q), want the primary-root path", full, label)
	}
	if _, err := os.Lstat(full); err == nil {
		t.Fatal("the fallback path exists; the test fixture is wrong")
	}
}

func TestRelativePathCannotEscapeTheWorkspace(t *testing.T) {
	project := t.TempDir()
	// ../ 在任何根下都越界：多根不是放宽包含性守卫。
	roots := rootsWith(project, "项目根")
	if _, _, err := completionResolvePath(roots, "../escape.txt", ""); err == nil {
		t.Fatal("a ../ path was accepted")
	}
	if _, _, err := completionResolvePath(roots, "a/../../escape.txt", ""); err == nil {
		t.Fatal("a nested ../ path was accepted")
	}
}
