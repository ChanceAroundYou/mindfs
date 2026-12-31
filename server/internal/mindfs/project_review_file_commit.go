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
	out, err := ownerGitOutput(ctx, root, "--no-replace-objects", "--literal-pathspecs", "ls-tree", "-z", commit, "--", rel)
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
	blob, err := ownerGitOutput(ctx, baseline.Root, "--no-replace-objects", "cat-file", "blob", blobOID)
	if err != nil || !bytes.Equal(content, blob) {
		return out
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(out), &fields) != nil || fields == nil {
		return out
	}
	commitJSON, _ := json.Marshal(baseline.Commit)
	fields["verified_commit"] = commitJSON
	if change, ok := projectReviewSinglePathChange(ctx, baseline.Root, baseline.Commit, rel, blobOID); ok {
		changeJSON, _ := json.Marshal(change)
		fields["verified_single_path_change"] = changeJSON
	}
	updated, err := json.Marshal(fields)
	if err != nil {
		return out
	}
	return string(updated)
}

func projectReviewSinglePathChange(ctx context.Context, root, commit, rel, blobOID string) (string, bool) {
	if !projectReviewGitOID(commit) || !projectReviewGitOID(blobOID) {
		return "", false
	}
	commitData, err := ownerGitOutput(ctx, root, "--no-replace-objects", "cat-file", "commit", commit)
	if err != nil {
		return "", false
	}
	headers, _, hasBody := strings.Cut(string(commitData), "\n\n")
	if !hasBody {
		return "", false
	}
	parents := 0
	parent := ""
	trees := 0
	for _, line := range strings.Split(headers, "\n") {
		if strings.HasPrefix(line, "tree ") {
			trees++
			if !projectReviewGitOID(strings.TrimPrefix(line, "tree ")) {
				return "", false
			}
		}
		if strings.HasPrefix(line, "parent ") {
			parents++
			parent = strings.TrimPrefix(line, "parent ")
		}
	}
	if trees != 1 || parents != 1 || !projectReviewGitOID(parent) {
		return "", false
	}
	shallow, err := ownerGitOutput(ctx, root, "--no-replace-objects", "rev-parse", "--is-shallow-repository")
	if err != nil || strings.TrimSpace(string(shallow)) != "false" {
		return "", false
	}
	raw, err := ownerGitOutput(ctx, root, "--no-replace-objects", "diff-tree", "-r", "--raw", "-z", "--no-abbrev", "--no-commit-id", "--no-renames", "--ignore-submodules=none", "--no-relative", parent, commit, "--")
	if err != nil {
		return "", false
	}
	meta, rest, ok := strings.Cut(string(raw), "\x00")
	listedPath, trailing, hasPath := strings.Cut(rest, "\x00")
	if !ok || !hasPath || trailing != "" || listedPath != filepath.ToSlash(rel) {
		return "", false
	}
	parts := strings.Fields(meta)
	if len(parts) != 5 {
		return "", false
	}
	oldMode := strings.TrimPrefix(parts[0], ":")
	oldOID, newOID, status := parts[2], parts[3], parts[4]
	if parts[1] != "100644" || newOID != blobOID {
		return "", false
	}
	switch status {
	case "A":
		if oldMode == "000000" {
			return "added", true
		}
	case "M":
		if oldMode == "100644" && oldOID != newOID {
			return "modified", true
		}
	}
	return "", false
}

func projectReviewGitOID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	for _, c := range oid {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func projectReviewCanonicalPath(path string) bool {
	return path != "" && !strings.Contains(path, "\\") && !pathpkg.IsAbs(path) && pathpkg.Clean(path) == path && filepath.IsLocal(filepath.FromSlash(path))
}
