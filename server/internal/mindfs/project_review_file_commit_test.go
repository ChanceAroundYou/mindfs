package mindfs

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectReviewVerifiedCommit(t *testing.T) {
	root, commit, body := reviewBlobRepo(t)
	base := ProjectDeliveryBaseline{Git: true, Root: root, Commit: commit}
	page := func(path string, content []byte, offset, next, size int, truncated, redacted bool) string {
		b, _ := json.Marshal(map[string]any{"path": path, "content": string(content), "offset": offset, "next_offset": next, "size": size, "truncated": truncated, "redacted": redacted})
		return string(b)
	}

	// Verification uses the already returned page bytes, not a second disk read.
	if err := os.Remove(filepath.Join(root, "result.txt")); err != nil {
		t.Fatal(err)
	}
	original := page("result.txt", body, 0, len(body), len(body), false, false)
	got := projectReviewVerifiedCommit(context.Background(), base, root, original)
	var marked map[string]any
	if err := json.Unmarshal([]byte(got), &marked); err != nil || marked["verified_commit"] != commit {
		t.Fatalf("verified response = %s (decode err %v)", got, err)
	}
	if marked["verified_single_path_change"] != nil {
		t.Fatalf("root commit cannot prove a unique-parent change: %v", marked)
	}

	checks := map[string]string{
		"non git":       page("result.txt", body, 0, len(body), len(body), false, false),
		"partial":       page("result.txt", body[:len(body)-1], 0, len(body)-1, len(body), true, false),
		"truncated":     page("result.txt", body, 0, len(body), len(body), true, false),
		"redacted":      page("result.txt", body, 0, len(body), len(body), false, true),
		"byte mismatch": page("result.txt", []byte(strings.TrimSuffix(string(body), "\n")), 0, len(body)-1, len(body)-1, false, false),
		"out of root":   page("../result.txt", body, 0, len(body), len(body), false, false),
		"noncanonical":  page("./result.txt", body, 0, len(body), len(body), false, false),
		"missing page":  `{"path":"result.txt","content":"x"}`,
	}
	baseNoGit := base
	baseNoGit.Git = false
	for name, out := range checks {
		t.Run(name, func(t *testing.T) {
			b := base
			if name == "non git" {
				b = baseNoGit
			}
			if got := projectReviewVerifiedCommit(context.Background(), b, root, out); got != out {
				t.Fatalf("failed verification changed response: %s", got)
			}
		})
	}
}

func TestProjectReviewVerifiedCommitResolvesUnderReadRoot(t *testing.T) {
	repo, commit, body := reviewBlobRepo(t)
	readRoot := filepath.Join(repo, "subdir")
	if err := os.Mkdir(readRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readRoot, "result.txt"), []byte("different same-name file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	baseline := ProjectDeliveryBaseline{Git: true, Root: repo, Commit: commit}
	page := func(path string, data []byte) string {
		b, _ := json.Marshal(map[string]any{"path": path, "content": string(data), "offset": 0, "next_offset": len(data), "size": len(data), "truncated": false, "redacted": false})
		return string(b)
	}
	for _, tc := range []struct {
		name string
		path string
		data []byte
	}{
		{"same name different content", "result.txt", []byte("different same-name file\n")},
		{"outside read root", "../result.txt", body},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := page(tc.path, tc.data)
			if got := projectReviewVerifiedCommit(context.Background(), baseline, readRoot, out); got != out {
				t.Fatalf("unexpected verified marker: %s", got)
			}
		})
	}
}

func TestProjectFixedCommitRegularBlob(t *testing.T) {
	root, commit, _ := reviewBlobRepo(t)
	if _, err := projectFixedCommitRegularBlob(context.Background(), root, commit, "result.txt"); err != nil {
		t.Fatalf("tracked regular file: %v", err)
	}
	for _, path := range []string{"untracked.txt", "ignored.txt", "../outside.txt", "./result.txt"} {
		if _, err := projectFixedCommitRegularBlob(context.Background(), root, commit, path); err == nil {
			t.Errorf("path %q unexpectedly resolved", path)
		}
	}
	if _, err := projectFixedCommitRegularBlob(context.Background(), filepath.Join(root, "missing"), commit, "result.txt"); err == nil {
		t.Fatal("Git lookup error unexpectedly succeeded")
	}
}

func TestProjectReviewSinglePathChange(t *testing.T) {
	root, addCommit, modifiedCommit, addBody, modifiedBody := reviewChangeRepo(t)
	page := func(data []byte) string {
		b, _ := json.Marshal(map[string]any{"path": "result.txt", "content": string(data), "offset": 0, "next_offset": len(data), "size": len(data), "truncated": false, "redacted": false})
		return string(b)
	}
	for _, tc := range []struct {
		name, commit, want string
		body               []byte
	}{
		{"added", addCommit, "added", addBody},
		{"modified", modifiedCommit, "modified", modifiedBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := ProjectDeliveryBaseline{Git: true, Root: root, Commit: tc.commit}
			var got map[string]any
			if err := json.Unmarshal([]byte(projectReviewVerifiedCommit(context.Background(), base, root, page(tc.body))), &got); err != nil || got["verified_single_path_change"] != tc.want {
				t.Fatalf("single path marker=%v err=%v", got, err)
			}
		})
	}
	// A two-file commit cannot be called a single-path change, even when one
	// returned file matches its committed blob.
	changed := []byte("third body\n")
	if err := os.WriteFile(filepath.Join(root, "result.txt"), changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "other.txt"), []byte("other\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", "result.txt", "other.txt")
	reviewGit(t, root, "commit", "-m", "multiple files")
	multi := reviewGitText(t, root, "rev-parse", "HEAD")
	base := ProjectDeliveryBaseline{Git: true, Root: root, Commit: multi}
	var got map[string]any
	if err := json.Unmarshal([]byte(projectReviewVerifiedCommit(context.Background(), base, root, page(changed))), &got); err != nil || got["verified_single_path_change"] != nil {
		t.Fatalf("multi-file commit marker=%v err=%v", got, err)
	}
}

func reviewChangeRepo(t *testing.T) (root, added, modifiedCommit string, body, modified []byte) {
	t.Helper()
	root = t.TempDir()
	reviewGit(t, root, "init")
	reviewGit(t, root, "config", "user.name", "test")
	reviewGit(t, root, "config", "user.email", "test@example.invalid")
	reviewGit(t, root, "commit", "--allow-empty", "-m", "parent")
	body = []byte("added body\n")
	if err := os.WriteFile(filepath.Join(root, "result.txt"), body, 0600); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", "result.txt")
	reviewGit(t, root, "commit", "-m", "add result")
	added = reviewGitText(t, root, "rev-parse", "HEAD")
	modified = []byte("modified body\n")
	if err := os.WriteFile(filepath.Join(root, "result.txt"), modified, 0600); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", "result.txt")
	reviewGit(t, root, "commit", "-m", "modify result")
	modifiedCommit = reviewGitText(t, root, "rev-parse", "HEAD")
	return
}

func reviewGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func reviewGitText(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func reviewBlobRepo(t *testing.T) (string, string, []byte) {
	t.Helper()
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.invalid")
	body := []byte("exact body with trailing newline\n")
	if err := os.WriteFile(filepath.Join(root, "result.txt"), body, 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "result.txt")
	run("commit", "-m", "fixture")
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return root, strings.TrimSpace(string(out)), body
}
