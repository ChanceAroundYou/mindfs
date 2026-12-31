package mindfs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// projectReviewReads records successful router_read_file responses during one
// controlled review turn. The caller serializes observe and verify.
type projectReviewReads struct {
	pages map[string][]projectReviewPage
}
type projectReviewPage struct {
	start, end, size int64
	nonblank         bool
}

func (r *projectReviewReads) observe(args json.RawMessage, out string) {
	var in struct {
		Path     string `json:"path"`
		Offset   int64  `json:"offset"`
		MaxBytes int    `json:"max_bytes"`
	}
	var p struct {
		Path      *string `json:"path"`
		Content   *string `json:"content"`
		Offset    *int64  `json:"offset"`
		Next      *int64  `json:"next_offset"`
		Size      *int64  `json:"size"`
		Truncated *bool   `json:"truncated"`
		Redacted  *bool   `json:"redacted"`
	}
	if json.Unmarshal(args, &in) != nil || json.Unmarshal([]byte(out), &p) != nil || p.Path == nil || p.Content == nil || p.Offset == nil || p.Next == nil || p.Size == nil || p.Truncated == nil || p.Redacted == nil {
		return
	}
	if in.Path == "" || filepath.IsAbs(in.Path) || filepath.Clean(in.Path) != in.Path || in.Path == ".." || strings.HasPrefix(in.Path, ".."+string(filepath.Separator)) || *p.Path != in.Path || in.Offset != *p.Offset || in.Offset < 0 || in.MaxBytes < 0 || in.MaxBytes > routerReadFileMaxBytes || *p.Redacted {
		return
	}
	start, end, size := *p.Offset, *p.Next, *p.Size
	if size <= 0 || start >= size || end <= start || end > size || int64(len(*p.Content)) != end-start || *p.Truncated != (end < size) {
		return
	}
	limit := in.MaxBytes
	if limit == 0 {
		limit = routerReadFileDefaultBytes
	}
	if end-start > int64(limit) {
		return
	}
	if r.pages == nil {
		r.pages = make(map[string][]projectReviewPage)
	}
	r.pages[in.Path] = append(r.pages[in.Path], projectReviewPage{start, end, size, strings.TrimSpace(*p.Content) != ""})
}

func (r *projectReviewReads) verify(base ProjectDeliveryBaseline) error {
	if base.Scope == "" {
		return nil
	}
	files := projectScopeFiles(base)
	if len(files) == 0 {
		return fmt.Errorf("project review: invalid delivery scope %q", base.Scope)
	}
	for _, file := range files {
		pages := append([]projectReviewPage(nil), r.pages[file]...)
		sort.Slice(pages, func(i, j int) bool { return pages[i].start < pages[j].start })
		var end, size int64
		nonblank := false
		for _, p := range pages {
			if size == 0 {
				size = p.size
			}
			if p.size != size {
				return fmt.Errorf("project review: file %q changed during reading", file)
			}
			if p.start > end {
				break
			}
			if p.end > end {
				end = p.end
			}
			nonblank = nonblank || p.nonblank
		}
		if size == 0 || end != size || !nonblank {
			return fmt.Errorf("project review: file %q not fully read", file)
		}
	}
	return nil
}

func projectReviewEvidenceFailure(ctx context.Context, out string, err error, digest [sha256.Size]byte) string {
	// The workspace guard can mask a deadline behind a generic read failure.
	if ctx.Err() != nil {
		return "project review: rechecking evidence: " + ctx.Err().Error()
	}
	if err != nil || sha256.Sum256([]byte(out)) != digest {
		return "review evidence changed"
	}
	return ""
}
