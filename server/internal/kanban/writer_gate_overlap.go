package kanban

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// workspaceGitRoot identifies a real checkout boundary, including a linked
// worktree inside another checkout. A bare .git marker is not sufficient.
func workspaceGitRoot(parent context.Context, path string) string {
	if path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", path, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	root := strings.TrimSpace(string(out))
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	return filepath.Clean(root)
}

// workspaceAncestors are acquired as intent locks, so siblings can write concurrently
// while an exclusive writer of any ancestor excludes descendants. A linked
// Git checkout is a separate workspace even if it is physically nested.
func workspaceAncestors(ctx context.Context, path string) []string {
	if path == "" {
		return nil
	}
	boundary := workspaceGitRoot(ctx, path)
	var reversed []string
	for current := filepath.Dir(path); current != path; current = filepath.Dir(current) {
		// Do not acquire ancestors outside the checkout boundary.
		if boundary != "" {
			rel, err := filepath.Rel(boundary, current)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				break
			}
		}
		reversed = append(reversed, current)
		if current == boundary || current == filepath.Dir(current) {
			break
		}
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return reversed
}

func modeForWorkspace(exclusive bool) workspaceMode {
	if exclusive {
		return workspaceExclusive
	}
	return workspaceShared
}

func (g *WriterGate) acquireWorkspace(ctx context.Context, path, branch string, exclusive bool) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := normalizeWorkspaceKey(path, branch)
	releases := make([]func(), 0)
	for _, ancestor := range workspaceAncestors(ctx, key.path) {
		release, err := g.acquireWorkspaceExact(ctx, ancestor, "", workspaceIntent)
		if err != nil {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
			return nil, err
		}
		releases = append(releases, release)
	}
	release, err := g.acquireWorkspaceExact(ctx, key.path, key.branch, modeForWorkspace(exclusive))
	if err != nil {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
		return nil, err
	}
	releases = append(releases, release)
	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
		})
	}, nil
}

// TryAcquireWorkspace 不阻塞地取**独占**许可：树被任何写者持有或有等待者时返回 false。
func (g *WriterGate) tryAcquireWorkspaceExact(path, branch string, mode workspaceMode) (bool, func()) {
	lock := g.workspaceLockFor(normalizeWorkspaceKey(path, branch))
	lock.mu.Lock()
	defer lock.mu.Unlock()
	if !lock.canGrant(mode) || len(lock.waiters) > 0 {
		return false, nil
	}
	lock.add(mode)
	releaseOnce := sync.Once{}
	return true, func() { releaseOnce.Do(func() { lock.release(mode) }) }
}

func (g *WriterGate) TryAcquireWorkspace(path, branch string) (bool, func()) {
	key := normalizeWorkspaceKey(path, branch)
	var releases []func()
	for _, ancestor := range workspaceAncestors(context.Background(), key.path) {
		ok, release := g.tryAcquireWorkspaceExact(ancestor, "", workspaceIntent)
		if !ok {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
			return false, nil
		}
		releases = append(releases, release)
	}
	ok, release := g.tryAcquireWorkspaceExact(key.path, key.branch, workspaceExclusive)
	if !ok {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
		return false, nil
	}
	releases = append(releases, release)
	var once sync.Once
	return true, func() {
		once.Do(func() {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
		})
	}
}
