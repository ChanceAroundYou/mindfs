package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"mindfs/server/internal/gitview"
)

const routerReadGitDiffMaxBytes = 16384

var routerReadCommitPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

func (e *routerToolEnv) readGitDiffTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_read_git_diff",
		Object: RouterToolTask,
		Action: "read_git_diff",
		Description: "只读：读取授权工作区根内某个文件的工作区差异，或指定 commit 对该文件的差异。" +
			"path 必须是根内相对路径且仓库根必须等于授权根；拒绝符号链接、敏感路径、跨仓库与非法 commit。" +
			"内容最多返回 16384 字节，敏感值替换为 [REDACTED]，超长截断并标 truncated=true。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"path":   map[string]any{"type": "string", "minLength": 1, "description": "授权根内的文件相对路径"},
			"commit": map[string]any{"type": "string", "pattern": "^[0-9a-fA-F]{7,40}$", "description": "可选；省略读取工作区未提交差异，给出则读该提交中的文件差异"},
		}, []string{"path"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			var args struct {
				Path   string `json:"path"`
				Commit string `json:"commit"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			resolved, err := target.resolvePath(args.Path, routerReadResolveOptions{allowMissingFinal: true})
			if err != nil {
				return "", err
			}
			if resolved.Info != nil && resolved.Info.IsDir() {
				return "", errors.New("router read git diff path must be a file")
			}
			repo, err := gitview.ResolveRepositoryForPath(ctx, target.root)
			if err != nil {
				return "", fmt.Errorf("resolve git repository: %w", err)
			}
			if !sameRouterReadPath(repo.Path, target.root) {
				return "", fmt.Errorf("%w: git repository root differs from authorized root", ErrRouterReadOutOfRoot)
			}
			commit := strings.TrimSpace(args.Commit)
			var diff gitview.DiffResult
			if commit == "" {
				diff, err = gitview.ReadDiff(ctx, target.root, resolved.Rel)
			} else {
				if !routerReadCommitPattern.MatchString(commit) {
					return "", errors.New("commit must be 7-40 hex characters")
				}
				diff, err = gitview.ReadCommitDiff(ctx, target.root, commit, resolved.Rel)
			}
			if err != nil {
				return "", fmt.Errorf("read git diff: %w", err)
			}
			content, redacted := redactRouterReadContent(diff.Content)
			content, truncated := truncateRouterReadContent(content, routerReadGitDiffMaxBytes)
			return marshalRouterToolJSON(map[string]any{
				"path":      resolved.Rel,
				"status":    diff.Status,
				"additions": diff.Additions,
				"deletions": diff.Deletions,
				"content":   content,
				"truncated": truncated,
				"redacted":  redacted,
			})
		},
	}
}

func sameRouterReadPath(a, b string) bool {
	cleanA, err := filepath.Abs(a)
	if err != nil {
		return false
	}
	cleanB, err := filepath.Abs(b)
	if err != nil {
		return false
	}
	if eval, err := filepath.EvalSymlinks(cleanA); err == nil {
		cleanA = eval
	}
	if eval, err := filepath.EvalSymlinks(cleanB); err == nil {
		cleanB = eval
	}
	return filepath.Clean(cleanA) == filepath.Clean(cleanB)
}
