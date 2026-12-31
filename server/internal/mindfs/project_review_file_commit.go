package mindfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	pathpkg "path"
	"path/filepath"
	"strings"
)

// projectFixedCommitRegularBlob resolves one literal path to an ordinary
// non-executable blob in a fixed commit. Errors intentionally collapse at
// call sites that already expose a stable domain-specific error.
func projectFixedCommitRegularBlob(ctx context.Context, root, commit, rel string) (string, error) {
	if root == "" || commit == "" || rel == "" || filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		return "", errors.New("project review: committed file blob unavailable")
	}
	rel = filepath.ToSlash(rel)
	if !projectReviewCanonicalPath(rel) {
		return "", errors.New("project review: committed file blob unavailable")
	}
	out, err := projectBaselineGit(ctx, root, "--literal-pathspecs", "ls-tree", "-z", commit, "--", rel)
	if err != nil {
		return "", err
	}
	entry := strings.TrimSuffix(string(out), "\x00")
	meta, listedPath, ok := strings.Cut(entry, "\t")
	parts := strings.Fields(meta)
	if !ok || listedPath != filepath.ToSlash(rel) || len(parts) != 3 || parts[0] != "100644" || parts[1] != "blob" || parts[2] == "" {
		return "", errors.New("project review: committed file blob unavailable")
	}
	return parts[2], nil
}

// projectReviewVerifiedCommit adds a commit marker only when the captured
// router_read_file response itself is one complete, unredacted page and its
// bytes match the fixed commit's literal regular-file blob.
func projectReviewVerifiedCommit(ctx context.Context, baseline ProjectDeliveryBaseline, readRoot, out string) string {
	if !baseline.Git || baseline.Root == "" || baseline.Commit == "" {
		return out
	}
	var page struct {
		Path      *string `json:"path"`
		Content   *string `json:"content"`
		Offset    *int64  `json:"offset"`
		Next      *int64  `json:"next_offset"`
		Size      *int64  `json:"size"`
		Truncated *bool   `json:"truncated"`
		Redacted  *bool   `json:"redacted"`
	}
	if json.Unmarshal([]byte(out), &page) != nil || page.Path == nil || page.Content == nil || page.Offset == nil || page.Next == nil || page.Size == nil || page.Truncated == nil || page.Redacted == nil {
		return out
	}
	content := []byte(*page.Content)
	if *page.Offset != 0 || *page.Size <= 0 || *page.Next != *page.Size || int64(len(content)) != *page.Size || *page.Truncated || *page.Redacted || !projectReviewCanonicalPath(*page.Path) || readRoot == "" {
		return out
	}
	full := filepath.Join(readRoot, filepath.FromSlash(*page.Path))
	rel, err := filepath.Rel(baseline.Root, full)
	if err != nil || !filepath.IsLocal(rel) {
		return out
	}
	blobOID, err := projectFixedCommitRegularBlob(ctx, baseline.Root, baseline.Commit, rel)
	if err != nil {
		return out
	}
	blob, err := ownerGitOutput(ctx, baseline.Root, "cat-file", "blob", blobOID)
	if err != nil || !bytes.Equal(content, blob) {
		return out
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(out), &fields) != nil || fields == nil {
		return out
	}
	commitJSON, _ := json.Marshal(baseline.Commit)
	fields["verified_commit"] = commitJSON
	updated, err := json.Marshal(fields)
	if err != nil {
		return out
	}
	return string(updated)
}

func projectReviewCanonicalPath(path string) bool {
	return path != "" && !strings.Contains(path, "\\") && !pathpkg.IsAbs(path) && pathpkg.Clean(path) == path && filepath.IsLocal(filepath.FromSlash(path))
}
