package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"strings"
)

func (e *routerToolEnv) projectFindFiles() RouterToolSpec {
	return RouterToolSpec{Name: "project_find_files", Class: RouterToolRead, Mutability: RouterToolReadOnly, Object: RouterToolTask, Action: "find_files",
		Description: "列出授权根或 path 相对目录的直接子项。传 query 按文件名片段递归查找，忽略大小写。跳过隐藏项、敏感路径、链接与依赖目录。最多 80 项，truncated 时缩小目录。",
		InputSchema: objectSchema(map[string]any{
			"path":  map[string]any{"type": "string", "description": "目录相对路径，默认根目录"},
			"query": map[string]any{"type": "string", "description": "文件名片段"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Path  string `json:"path"`
				Query string `json:"query"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			return target.findProjectFiles(ctx, strings.TrimSpace(args.Path), strings.ToLower(strings.TrimSpace(args.Query)))
		}}
}

func (t *routerReadTarget) findProjectFiles(ctx context.Context, dir, query string) (string, error) {
	if dir == "" {
		dir = "."
	}
	if dir != "." {
		p, err := t.resolvePath(dir, routerReadResolveOptions{})
		if err != nil {
			return "", err
		}
		if !p.Info.IsDir() || strings.HasPrefix(p.Rel, ".") || strings.Contains(p.Rel, "/.") {
			return "", errors.New("visible directory required")
		}
		dir = p.Rel
	}
	root, err := os.OpenRoot(t.root)
	if err != nil {
		return "", errors.New("project root unavailable")
	}
	defer root.Close()
	paths := []string{}
	queue := []string{dir}
	truncated := false
	budget := 16000
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		current := queue[0]
		queue = queue[1:]
		if current != "." {
			p, err := t.resolvePath(current, routerReadResolveOptions{})
			if err != nil || !p.Info.IsDir() {
				truncated = true
				continue
			}
		}
		d, err := root.Open(current)
		if err != nil {
			truncated = true
			continue
		}
		entries, err := d.ReadDir(budget + 1)
		d.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			truncated = true
			continue
		}
		if len(entries) > budget {
			entries = entries[:budget]
			truncated = true
		}
		budget -= len(entries)
		for _, entry := range entries {
			name := entry.Name()
			rel := path.Join(current, name)
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || entry.Type()&os.ModeSymlink != 0 || routerReadSensitivePath(rel) {
				continue
			}
			if strings.ContainsAny(name, "\\\r\n") || len(rel) > 512 {
				truncated = true
				continue
			}
			if entry.IsDir() {
				if query != "" {
					queue = append(queue, rel)
					continue
				}
				rel += "/"
			} else if !entry.Type().IsRegular() || !strings.Contains(strings.ToLower(name), query) {
				continue
			}
			if len(paths) >= 80 {
				truncated = true
				break
			}
			if _, secret := redactRouterReadContent(rel); !secret {
				paths = append(paths, rel)
			}
		}
		if budget <= 0 || len(paths) >= 80 {
			truncated = truncated || len(queue) > 0
			break
		}
	}
	sort.Strings(paths)
	return marshalRouterToolJSON(map[string]any{"paths": paths, "truncated": truncated})
}
