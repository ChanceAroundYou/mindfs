package gitview

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func installFakeGitRecorder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "git-invoked")
	script := "#!/bin/sh\necho invoked >> " + marker + "\nexit 128\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

func TestLoadRepoContextNonRepoSkipsGitProcess(t *testing.T) {
	dir := t.TempDir()
	if hasGitMetadataAncestor(dir) {
		t.Skip("temp dir resolves inside a git repo")
	}
	marker := installFakeGitRecorder(t)

	if _, err := loadRepoContext(context.Background(), dir); err == nil {
		t.Fatal("loadRepoContext on non-repo should error")
	} else if !isNotRepoError(err) {
		t.Fatalf("error %q should be recognized as not-a-repo", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("non-repo probe should not spawn git (marker stat err=%v)", err)
	}
}

func TestResolveRepositoryForPathNonRepoSkipsGitProcess(t *testing.T) {
	dir := t.TempDir()
	if hasGitMetadataAncestor(dir) {
		t.Skip("temp dir resolves inside a git repo")
	}
	marker := installFakeGitRecorder(t)

	if _, err := ResolveRepositoryForPath(context.Background(), filepath.Join(dir, "file.txt")); err == nil {
		t.Fatal("ResolveRepositoryForPath on non-repo should error")
	} else if !isNotRepoError(err) {
		t.Fatalf("error %q should be recognized as not-a-repo", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("non-repo resolve should not spawn git (marker stat err=%v)", err)
	}
}

func TestHasGitMetadataAncestorFindsRepoFromSubdir(t *testing.T) {
	root := initTestRepo(t)
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if !hasGitMetadataAncestor(sub) {
		t.Fatal("subdirectory of a git repo should have git metadata ancestor")
	}
}