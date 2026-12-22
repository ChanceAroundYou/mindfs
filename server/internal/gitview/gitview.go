package gitview

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"mindfs/server/internal/fs"
)

func ListWorktrees(ctx context.Context, rootPath string) (WorktreeListResult, error) {
	if _, err := loadRepoContext(ctx, rootPath); err != nil {
		if isNotRepoError(err) {
			// 与 ListStatus/ListHistory 一致：非 git 根不是错误，只是没有 worktree。
			// 曾经这里直接把 git 的报错抛成 400，前端把
			// "exit status 128: fatal: not a git repository" 原样渲染到面板上。
			return WorktreeListResult{}, nil
		}
		return WorktreeListResult{}, err
	}
	output, err := runGit(ctx, rootPath, "worktree", "list", "--porcelain")
	if err != nil {
		return WorktreeListResult{}, err
	}
	currentRoot, err := filepath.Abs(rootPath)
	if err != nil {
		currentRoot = rootPath
	}
	currentRoot = filepath.Clean(currentRoot)

	var items []WorktreeItem
	var item WorktreeItem
	flush := func() {
		if strings.TrimSpace(item.Path) == "" {
			item = WorktreeItem{}
			return
		}
		cleanPath := filepath.Clean(item.Path)
		item.Path = cleanPath
		item.Current = samePath(cleanPath, currentRoot)
		items = append(items, item)
		item = WorktreeItem{}
	}
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			flush()
			continue
		}
		key, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		switch key {
		case "worktree":
			if strings.TrimSpace(item.Path) != "" {
				flush()
			}
			item.Path = value
		case "HEAD":
			item.Head = value
		case "branch":
			item.Branch = strings.TrimPrefix(value, "refs/heads/")
		}
	}
	if err := scanner.Err(); err != nil {
		return WorktreeListResult{}, err
	}
	flush()
	return WorktreeListResult{Items: items}, nil
}

func ResolveRepositoryForPath(ctx context.Context, filePath string) (RepositoryInfo, error) {
	dir := nearestExistingDir(filePath)
	if dir == "" {
		return RepositoryInfo{}, errors.New("path required")
	}
	if !hasGitMetadataAncestor(dir) {
		return RepositoryInfo{}, errNotGitRepo
	}
	repoRootOutput, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return RepositoryInfo{}, err
	}
	repoRoot := strings.TrimSpace(repoRootOutput)
	if repoRoot == "" {
		return RepositoryInfo{}, errors.New("empty git repo root")
	}
	if resolvedRepoRoot, err := filepath.EvalSymlinks(repoRoot); err == nil {
		repoRoot = filepath.Clean(resolvedRepoRoot)
	} else {
		repoRoot = filepath.Clean(repoRoot)
	}
	headOutput, err := runGit(ctx, repoRoot, "rev-parse", "HEAD")
	if err != nil {
		headOutput = ""
	}
	return RepositoryInfo{
		Path: repoRoot,
		Head: strings.TrimSpace(headOutput),
	}, nil
}

func nearestExistingDir(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return path
		}
		return filepath.Dir(path)
	}
	dir := filepath.Dir(path)
	for dir != "" && dir != "." && dir != string(filepath.Separator) {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
		next := filepath.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

func AddWorktree(ctx context.Context, rootPath, targetPath, branchMode, branch string) error {
	if _, err := loadRepoContext(ctx, rootPath); err != nil {
		return err
	}
	if branchMode != "new" && branchMode != "existing" {
		return errors.New("invalid branch mode")
	}
	if _, err := runGit(ctx, rootPath, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch name: %w", err)
	}
	args := []string{"worktree", "add"}
	if branchMode == "new" {
		if strings.TrimSpace(branch) == "" {
			return errors.New("branch required")
		}
		args = append(args, "-b", branch)
	} else if strings.TrimSpace(branch) == "" {
		return errors.New("branch required")
	}
	args = append(args, targetPath)
	if branchMode != "new" && strings.TrimSpace(branch) != "" {
		args = append(args, branch)
	}
	_, err := runGit(ctx, rootPath, args...)
	return err
}

// CurrentBranch 返回 dir 当前 checkout 的分支名；detached HEAD 返回空串。
// 合并回主分支时要拿它当目标：任务树存在时主 checkout 仍在主分支上不动，
// 这正是「任务树 → main」最后一段的落点。
func CurrentBranch(ctx context.Context, dir string) (string, error) {
	out, err := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "HEAD" {
		return "", nil
	}
	return branch, nil
}

// AddWorktreeFrom 建一棵新分支的 worktree，**基线取 base 的 tip**（而不是主
// checkout 的 HEAD）。
//
// 为什么需要：工作流节点的独立树必须从 Run 的集成分支切出来。任务级 worktree
// 存在时集成分支就是任务树分支；按 HEAD 切会让节点树落在主 checkout 的位置上，
// 既看不到任务树里已有的活，合回任务树时也不会冲突 —— 悄悄丢掉中间那一段。
// base 为空或不是 new 分支时退回 AddWorktree（behavior identical）。
func AddWorktreeFrom(ctx context.Context, rootPath, targetPath, branchMode, branch, base string) error {
	base = strings.TrimSpace(base)
	if base == "" || branchMode != "new" {
		return AddWorktree(ctx, rootPath, targetPath, branchMode, branch)
	}
	if _, err := loadRepoContext(ctx, rootPath); err != nil {
		return err
	}
	if _, err := runGit(ctx, rootPath, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch name: %w", err)
	}
	if _, err := runGit(ctx, rootPath, "rev-parse", "-q", "--verify", base+"^{commit}"); err != nil {
		return fmt.Errorf("基线分支 %s 不存在：%w", base, err)
	}
	_, err := runGit(ctx, rootPath, "worktree", "add", "-b", branch, targetPath, base)
	return err
}

func RemoveWorktree(ctx context.Context, rootPath string) error {
	return removeWorktree(ctx, rootPath, false)
}

// RemoveWorktreeForce 与 RemoveWorktree 相同，但带 --force。
//
// 只有调用方**已经**明确同意丢弃工作区里的未提交改动时才用（例如面板里二次确认过的
// force 关闭）。非 force 时 git 会拒绝拆除脏工作区，这是数据保护，不要在这里绕过。
func RemoveWorktreeForce(ctx context.Context, rootPath string) error {
	return removeWorktree(ctx, rootPath, true)
}

func removeWorktree(ctx context.Context, rootPath string, force bool) error {
	isWorktree, err := IsWorktree(rootPath)
	if err != nil {
		return err
	}
	if !isWorktree {
		return errors.New("current root is not a git worktree")
	}
	commonDir, err := runGit(ctx, rootPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	commonDir = strings.TrimSpace(commonDir)
	if commonDir == "" {
		return errors.New("empty git common dir")
	}
	cleanRoot := filepath.Clean(rootPath)
	args := []string{"--git-dir", commonDir, "worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, cleanRoot)
	cmd := newGitCommand(ctx, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Printf("[git] command.error dir=%q args=%q err=%v output=%q", "", cmd.Args[1:], err, strings.TrimSpace(string(output)))
		return fmt.Errorf("git %s failed: %w: %s", strings.Join(cmd.Args[1:], " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

// errDiffNotFound 表示该路径当前没有任何可显示的改动（未跟踪/被忽略/工作区干净）。
// 对「关联文件」而言这是「无变更」而非错误，调用方据此回空结果。
var errDiffNotFound = errors.New("git diff not found for path")

func (r repoContext) diffContent(ctx context.Context, item StatusItem) (string, error) {
	repoPath := r.toRepoPath(item.Path)
	if item.Status == "??" {
		target := filepath.Join(r.rootPath, filepath.FromSlash(item.Path))
		return diffAgainstEmptyFile(ctx, r.repoRoot, target)
	}
	parts := make([]string, 0, 2)
	cachedBytes, err := runGitBytes(ctx, r.repoRoot, "diff", "--no-ext-diff", "--cached", "--", repoPath)
	if err != nil {
		return "", err
	}
	cached := decodeGitDiffOutput(cachedBytes, filepath.Ext(item.Path))
	if strings.TrimSpace(cached) != "" {
		parts = append(parts, strings.TrimRight(cached, "\n"))
	}
	workingTreeBytes, err := runGitBytes(ctx, r.repoRoot, "diff", "--no-ext-diff", "--", repoPath)
	if err != nil {
		return "", err
	}
	workingTree := decodeGitDiffOutput(workingTreeBytes, filepath.Ext(item.Path))
	if strings.TrimSpace(workingTree) != "" {
		parts = append(parts, strings.TrimRight(workingTree, "\n"))
	}
	return strings.Join(parts, "\n\n"), nil
}

func diffAgainstEmptyFile(ctx context.Context, repoRoot, targetPath string) (string, error) {
	tmpFile, err := os.CreateTemp("", "mindfs-git-empty-*")
	if err != nil {
		return "", err
	}
	tmpName := tmpFile.Name()
	tmpFile.Close()
	defer os.Remove(tmpName)
	cmd := newGitCommand(ctx, "-C", repoRoot, "diff", "--no-index", "--no-ext-diff", "--", tmpName, targetPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// git diff --no-index returns exit code 1 when differences exist.
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return decodeGitDiffOutput(out, filepath.Ext(targetPath)), nil
		}
		return "", formatGitError(err, out)
	}
	return decodeGitDiffOutput(out, filepath.Ext(targetPath)), nil
}

func countFileLines(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if len(data) == 0 {
		return 0, nil
	}
	count := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		count += 1
	}
	return count, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := runGitBytes(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func runGitBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	// Add timeout if not already set (30 seconds for Windows compatibility)
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	cmd := newGitCommand(ctx, append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		log.Printf("[git] command.error dir=%q args=%q err=%v output=%q", dir, append([]string{"-C", dir}, args...), err, strings.TrimSpace(string(out)))
		return nil, formatGitError(err, out)
	}
	return out, nil
}

func decodeGitDiffOutput(out []byte, ext string) string {
	if utf8.Valid(out) {
		return string(out)
	}
	if decoded, _, ok := fs.TryDecodeText(out, ext); ok {
		return decoded
	}
	return string(out)
}

func formatGitError(err error, output []byte) error {
	text := strings.TrimSpace(string(output))
	if text == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, text)
}

var errNotGitRepo = errors.New("fatal: not a git repository (or any of the parent directories): .git")

// hasGitMetadataAncestor 先用文件系统检查最近祖先有没有 .git，避免对非 Git
// 目录周期性 fork git rev-parse 并在日志里刷 command.error（D12）。
func hasGitMetadataAncestor(path string) bool {
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
	}
	for {
		if _, err := os.Stat(filepath.Join(clean, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(clean)
		if parent == clean {
			return false
		}
		clean = parent
	}
}

func isNotRepoError(err error) bool {
	if errors.Is(err, errNotGitRepo) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not a git repository")
}

func pathJoinSlash(parts ...string) string {
	filtered := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			continue
		}
		filtered = append(filtered, strings.Trim(part, "/"))
	}
	return strings.Join(filtered, "/")
}
