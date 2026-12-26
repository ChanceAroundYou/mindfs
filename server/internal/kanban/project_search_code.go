package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
)

type projectSearchQuery struct {
	Query   string `json:"query"`
	Path    string `json:"path"`
	Glob    string `json:"glob"`
	Context int    `json:"context_lines"`
	Limit   int    `json:"limit"`
	Offset  int    `json:"offset"`
}

type projectSearchHit struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Start     int    `json:"start_line"`
	Text      string `json:"text"`
	Truncated bool   `json:"text_truncated,omitempty"`
}

func (e *routerToolEnv) projectSearchCode() RouterToolSpec {
	return RouterToolSpec{Name: "router_search_code", Object: RouterToolTask, Action: "search_code", Class: RouterToolRead, Mutability: RouterToolReadOnly,
		Description: "在授权目录按区分大小写的字面量搜索内容，glob 只匹配文件名。返回行号、上下文、next_offset。忽略隐藏项、链接、敏感项、依赖和二进制。scan_incomplete 时缩小目录。",
		InputSchema: objectSchema(map[string]any{
			"query": map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
			"path":  map[string]any{"type": "string"}, "glob": map[string]any{"type": "string"},
			"context_lines": map[string]any{"type": "integer", "minimum": 0, "maximum": 5},
			"limit":         map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			"offset":        map[string]any{"type": "integer", "minimum": 0},
		}, []string{"query"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var a projectSearchQuery
			if err := decodeRouterReadArgs(raw, &a); err != nil {
				return "", err
			}
			if a.Limit == 0 {
				a.Limit = 20
			}
			if a.Glob == "" {
				a.Glob = "*"
			}
			if _, err := path.Match(a.Glob, "x"); err != nil || strings.ContainsAny(a.Glob, "/\\") || len(a.Glob) > 256 || a.Offset < 0 || a.Limit < 1 || a.Limit > 50 || a.Context < 0 || a.Context > 5 || len([]rune(a.Query)) > 256 || strings.TrimSpace(a.Query) == "" || strings.ContainsAny(a.Query, "\r\n") {
				return "", errors.New("INVALID_SEARCH_ARGUMENTS")
			}
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			return target.searchProjectCode(ctx, a)
		}}
}

func (t *routerReadTarget) searchProjectCode(ctx context.Context, a projectSearchQuery) (string, error) {
	start := "."
	if a.Path != "" && a.Path != "." {
		p, err := t.resolvePath(a.Path, routerReadResolveOptions{})
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(p.Rel, ".") || strings.Contains(p.Rel, "/.") {
			return "", ErrRouterReadSensitive
		}
		start = p.Rel
	}
	root, err := os.OpenRoot(t.root)
	if err != nil {
		return "", errors.New("ROOT_UNAVAILABLE")
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hits := []projectSearchHit{}
	count, used, skipped, seen := 0, 0, 0, 0
	var scanned int64
	more, incomplete := false, false
	err = fs.WalkDir(root.FS(), start, func(rel string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		count++
		if count > 20000 || scanned >= 64<<20 {
			incomplete = true
			return fs.SkipAll
		}
		if err != nil {
			incomplete = true
			return nil
		}
		if rel == "." {
			return nil
		}
		name := d.Name()
		if len(rel) > 512 || strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "dist" || routerReadSensitivePath(rel) || strings.ContainsAny(rel, "\\\r\n") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if ok, _ := path.Match(a.Glob, name); !ok {
			return nil
		}
		if _, sensitive := redactRouterReadContent(rel); sensitive {
			return nil
		}
		p, err := t.resolvePath(rel, routerReadResolveOptions{requireRegular: true})
		if err != nil || p.Info.Size() > 1<<20 {
			skipped++
			return nil
		}
		f, _, err := openRouterReadBoundFile(p)
		if err != nil {
			skipped++
			return nil
		}
		b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
		f.Close()
		scanned += int64(len(b))
		if err != nil || len(b) > 1<<20 {
			skipped++
			return nil
		}
		text, err := decodeRouterReadText(b, false, false)
		if err != nil {
			skipped++
			return nil
		}
		if !strings.Contains(text, a.Query) {
			return nil
		}
		text, _ = redactRouterReadContent(text)
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if !strings.Contains(line, a.Query) {
				continue
			}
			seen++
			if seen <= a.Offset {
				continue
			}
			if len(hits) >= a.Limit || used >= 16<<10 {
				more = true
				return fs.SkipAll
			}
			lo, hi := max(0, i-a.Context), min(len(lines), i+a.Context+1)
			excerpt, cut := truncateRouterReadContent(strings.Join(lines[lo:hi], "\n"), 1800)
			if cut && !strings.Contains(excerpt, a.Query) {
				lo = i
				excerpt, _ = truncateRouterReadContent(line, 1800)
			}
			used += len(rel) + len(excerpt)
			hits = append(hits, projectSearchHit{rel, i + 1, lo + 1, excerpt, cut})
		}
		return nil
	})
	if err != nil {
		return "", errors.New("SEARCH_INTERRUPTED")
	}
	out := map[string]any{"matches": hits, "truncated": more || incomplete, "scan_incomplete": incomplete, "skipped": skipped, "task_id": t.auth.TaskID}
	if more {
		out["next_offset"] = a.Offset + len(hits)
	}
	return marshalRouterToolJSON(out)
}
