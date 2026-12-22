package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCompletionWorkspaceRootsSkipsGitInNonProjectDir(t *testing.T) {
	root := t.TempDir()
	if _, err := os.Stat(filepath.Join(root, ".git")); !os.IsNotExist(err) {
		t.Fatalf("fixture unexpectedly has .git: %v", err)
	}
	f := newCompletionFixtureAt(t, root, nil)
	roots, err := completionWorkspaceRoots(context.Background(), f.svc, f.store, f.task, nil, nil, "")
	if err != nil {
		t.Fatalf("completionWorkspaceRoots: %v", err)
	}
	if len(roots.allowed) != 1 {
		t.Fatalf("non-git project allowed roots = %+v, want only the primary root", roots.allowed)
	}
	if got := filepath.Clean(roots.allowed[0].path); got != filepath.Clean(root) {
		t.Fatalf("primary root = %q, want %q", got, root)
	}
}
