package gitview

import (
	"context"
	"strings"
)

// ListTrackedMatching 按 pathspec 列出仓库里已跟踪的文件，最多返回 limit 条。
// limit 用于把「拿一个模糊 pathspec 去问整个仓库」这类调用 bound 住：调用方只
// 需要知道候选是谁，不需要全量清单。
//
// 只看已跟踪文件：证据核对要的是「这个路径在仓库里确实存在」，未跟踪的构建产物
// 不该被当成登记过的证据。
func ListTrackedMatching(ctx context.Context, rootPath string, pathspec string, limit int) ([]string, error) {
	pathspec = strings.TrimSpace(pathspec)
	if pathspec == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 1
	}
	out, err := runGit(ctx, rootPath, "ls-files", "--", pathspec)
	if err != nil {
		return nil, err
	}
	items := make([]string, 0, limit)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		items = append(items, line)
		if len(items) >= limit {
			break
		}
	}
	return items, nil
}
