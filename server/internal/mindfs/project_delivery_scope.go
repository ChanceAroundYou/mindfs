package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CaptureScopedProjectDeliveryBaseline binds an explicit, complete delivery and
// dependency scope. Callers must establish the scope's completeness.
func CaptureScopedProjectDeliveryBaseline(ctx context.Context, path string, files []string) (ProjectDeliveryBaseline, error) {
	base, err := captureProjectGitIdentity(ctx, path, false)
	if err != nil || !base.Git {
		return base, err
	}
	if len(files) == 0 {
		return ProjectDeliveryBaseline{}, errors.New("project delivery: empty scope")
	}
	files = append([]string(nil), files...)
	sort.Strings(files)
	tracked := []string{"ls-files", "--error-unmatch", "--"}
	for i, f := range files {
		if f == "" || f == "." || !filepath.IsLocal(f) || filepath.Clean(f) != f || (i > 0 && f == files[i-1]) {
			return ProjectDeliveryBaseline{}, errors.New("project delivery: invalid scope")
		}
		// Never follow a scope path through a symlink outside the Git tree.
		p := base.Root
		for _, part := range strings.Split(f, string(filepath.Separator)) {
			p = filepath.Join(p, part)
			st, e := os.Lstat(p)
			if e != nil {
				return ProjectDeliveryBaseline{}, e
			}
			if st.Mode()&os.ModeSymlink != 0 || p == filepath.Join(base.Root, f) && !st.Mode().IsRegular() {
				return ProjectDeliveryBaseline{}, errors.New("project delivery: scope requires regular files without symlinks")
			}
		}
		tracked = append(tracked, ":(literal)"+filepath.ToSlash(f))
	}
	if _, err = projectBaselineGit(ctx, base.Root, tracked...); err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	branch, err := projectBaselineGit(ctx, base.Root, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	raw, _ := json.Marshal(files)
	base.Scope = string(raw)
	base.Branch = string(branch)
	dirty, err := scopedDeliveryStatus(ctx, base.Root, files)
	if err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	base.Dirty = dirty
	return base, nil
}

func projectScopeFiles(b ProjectDeliveryBaseline) []string {
	var files []string
	if json.Unmarshal([]byte(b.Scope), &files) != nil || len(files) == 0 {
		return nil
	}
	return files
}

func projectScopeContains(b ProjectDeliveryBaseline, rel string) bool {
	if rel == "" || filepath.IsAbs(rel) || filepath.Clean(rel) != rel || strings.HasPrefix(rel, "../") {
		return false
	}
	for _, f := range projectScopeFiles(b) {
		if rel == f {
			return true
		}
	}
	return false
}

func scopedDeliveryStatus(ctx context.Context, root string, files []string) (bool, error) {
	args := []string{"status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching", "--"}
	for _, f := range files {
		args = append(args, ":(literal)"+filepath.ToSlash(f))
	}
	out, err := projectBaselineGit(ctx, root, args...)
	return len(out) > 0, err
}

func verifyScopedProjectDeliveryBaseline(ctx context.Context, path string, expected ProjectDeliveryBaseline) error {
	invalid := errors.New("project delivery: scoped workspace changed; re-review required")
	files := projectScopeFiles(expected)
	if len(files) == 0 || expected.Dirty || expected.Commit == "" || expected.Branch == "" {
		return invalid
	}
	current, err := CaptureScopedProjectDeliveryBaseline(ctx, path, files)
	if err != nil {
		return err
	}
	if !current.Git || current.Root != expected.Root || current.Branch != expected.Branch || current.Dirty || current.Scope != expected.Scope {
		return invalid
	}
	if expected.Commit == current.Commit {
		return nil
	}
	if _, err = projectBaselineGit(ctx, path, "merge-base", "--is-ancestor", expected.Commit, current.Commit); err != nil {
		return invalid
	}
	args := []string{"diff", "--name-only", expected.Commit, current.Commit, "--"}
	for _, f := range files {
		args = append(args, ":(literal)"+filepath.ToSlash(f))
	}
	out, err := projectBaselineGit(ctx, path, args...)
	if err != nil || len(out) > 0 {
		return invalid
	}
	return nil
}
