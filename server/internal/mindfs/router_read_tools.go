package mindfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	routerReadFileDefaultBytes = 8192
	routerReadFileMaxBytes     = 16384
	routerReadLogDefaultBytes  = 4096
	routerReadLogMaxBytes      = 16384
)

// decodeRouterReadArgs 只接受 schema 里声明的字段；多字段（例如想夹带写入内容）
// 或未知参数一律拒绝，避免把写请求伪装成只读调用。
func decodeRouterReadArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("invalid arguments: trailing data")
	}
	return nil
}

func openRouterReadBoundFile(p routerReadPath) (*os.File, os.FileInfo, error) {
	f, err := os.Open(p.Abs)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", p.Rel, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("stat %s: %w", p.Rel, err)
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("router read path is not a regular file")
	}
	if p.Info != nil && !os.SameFile(p.Info, st) {
		_ = f.Close()
		return nil, nil, errors.New("router read path changed during validation")
	}
	return f, st, nil
}

func (e *routerToolEnv) readFileTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_read_file",
		Object: RouterToolTask,
		Action: "read_file",
		Description: "只读：读取本任务授权工作区根内的一个普通文本文件片段。path 必须是根内相对路径；" +
			"拒绝根外路径、符号链接、.git/.mindfs/密钥/凭据/.env 等敏感路径及二进制内容，" +
			"敏感值会以 [REDACTED] 返回。单次最多 16384 字节，超出请求直接拒绝；文件更长时按 " +
			"max_bytes 截断并返回 next_offset（字节偏移）继续翻页。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"path":      map[string]any{"type": "string", "minLength": 1, "description": "授权根内的相对文件路径"},
			"offset":    map[string]any{"type": "integer", "minimum": 0, "description": "字节偏移，默认 0"},
			"max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": routerReadFileMaxBytes, "description": "本次最多返回字节数，默认 8192"},
		}, []string{"path"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			var args struct {
				Path     string `json:"path"`
				Offset   int64  `json:"offset"`
				MaxBytes int    `json:"max_bytes"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			if args.Offset < 0 {
				return "", errors.New("offset must be >= 0")
			}
			maxBytes := args.MaxBytes
			if maxBytes == 0 {
				maxBytes = routerReadFileDefaultBytes
			}
			if maxBytes < 0 {
				return "", errors.New("max_bytes must be > 0")
			}
			if maxBytes > routerReadFileMaxBytes {
				return "", ErrRouterReadTooLarge
			}
			resolved, err := target.resolvePath(args.Path, routerReadResolveOptions{requireRegular: true})
			if err != nil {
				return "", err
			}
			f, st, err := openRouterReadBoundFile(resolved)
			if err != nil {
				return "", err
			}
			defer f.Close()
			buf := make([]byte, maxBytes+1)
			reader := io.NewSectionReader(f, args.Offset, int64(len(buf)))
			n, readErr := io.ReadFull(reader, buf)
			if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
				return "", fmt.Errorf("read %s: %w", resolved.Rel, readErr)
			}
			truncated := n > maxBytes
			if truncated {
				n = maxBytes
			}
			// An offset returned for a truncated page must not skip part of a
			// multibyte rune. Keep the next page aligned with what was returned.
			if truncated {
				for n > 0 && !utf8.RuneStart(buf[n]) && maxBytes-n < utf8.UTFMax-1 {
					n--
				}
				if n == 0 {
					return "", errors.New("max_bytes too small for the next character")
				}
			}
			text, err := decodeRouterReadText(buf[:n], args.Offset > 0, truncated)
			if err != nil {
				return "", err
			}
			text, redacted := redactRouterReadContent(text)
			result := map[string]any{
				"path":        resolved.Rel,
				"content":     text,
				"offset":      args.Offset,
				"next_offset": args.Offset + int64(n),
				"truncated":   truncated,
				"size":        st.Size(),
				"redacted":    redacted,
			}
			if args.Offset == 0 && !redacted && target.auth.TaskID == "" && e.projectReadTarget != nil && editableDocument(resolved.Rel) && st.Size() <= 2<<20 {
				data, err := io.ReadAll(io.NewSectionReader(f, 0, st.Size()))
				if err == nil && len(data) == int(st.Size()) && bytes.HasPrefix(data, buf[:n]) {
					result["version"] = projectPayloadHash(string(data))
				}
			}
			return marshalRouterToolJSON(result)
		},
	}
}

func (e *routerToolEnv) readLogTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_read_log",
		Object: RouterToolTask,
		Action: "read_log",
		Description: "只读：读取本任务授权工作区根内日志文件的尾部片段（.log 文件或 logs/ 目录）。" +
			"拒绝根外路径、符号链接、敏感路径与二进制内容；敏感值以 [REDACTED] 返回。" +
			"单次最多 16384 字节；文件更长时只取最后 max_bytes 字节并标 truncated=true。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"path":      map[string]any{"type": "string", "minLength": 1, "description": "授权根内的日志文件相对路径"},
			"max_bytes": map[string]any{"type": "integer", "minimum": 1, "maximum": routerReadLogMaxBytes, "description": "尾部最多返回字节数，默认 4096"},
		}, []string{"path"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			var args struct {
				Path     string `json:"path"`
				MaxBytes int    `json:"max_bytes"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			maxBytes := args.MaxBytes
			if maxBytes == 0 {
				maxBytes = routerReadLogDefaultBytes
			}
			if maxBytes < 0 {
				return "", errors.New("max_bytes must be > 0")
			}
			if maxBytes > routerReadLogMaxBytes {
				return "", ErrRouterReadTooLarge
			}
			resolved, err := target.resolvePath(args.Path, routerReadResolveOptions{requireRegular: true, logOnly: true})
			if err != nil {
				return "", err
			}
			f, st, err := openRouterReadBoundFile(resolved)
			if err != nil {
				return "", err
			}
			defer f.Close()
			size := st.Size()
			start := size - int64(maxBytes)
			if start < 0 {
				start = 0
			}
			truncated := start > 0
			reader := io.NewSectionReader(f, start, int64(maxBytes))
			data, readErr := io.ReadAll(reader)
			if readErr != nil {
				return "", fmt.Errorf("read log %s: %w", resolved.Rel, readErr)
			}
			text, err := decodeRouterReadText(data, truncated, false)
			if err != nil {
				return "", err
			}
			text, redacted := redactRouterReadContent(text)
			return marshalRouterToolJSON(map[string]any{
				"path":       resolved.Rel,
				"content":    text,
				"tail_bytes": len(data),
				"start_byte": start,
				"truncated":  truncated,
				"size":       size,
				"redacted":   redacted,
			})
		},
	}
}

func (e *routerToolEnv) readResourceTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_read_resource",
		Object: RouterToolTask,
		Action: "read_resource",
		Description: "只读：读取本任务授权范围内的资源事实（scope：授权项目/根与边界上限；worktree：任务工作区；" +
			"task：当前任务摘要）。只能查当前授权项目、根与任务；跨项目引用一律拒绝。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"kind":       map[string]any{"type": "string", "enum": []string{"scope", "worktree", "task"}, "description": "默认 scope"},
			"root_id":    map[string]any{"type": "string", "description": "可选；必须等于授权根 id"},
			"project_id": map[string]any{"type": "string", "description": "可选；必须等于授权项目 id"},
			"task_id":    map[string]any{"type": "string", "description": "可选；必须等于当前任务 id"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			var args struct {
				Kind      string `json:"kind"`
				RootID    string `json:"root_id"`
				ProjectID string `json:"project_id"`
				TaskID    string `json:"task_id"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			if args.RootID != "" && args.RootID != target.auth.RootID {
				return "", ErrRouterReadCrossProject
			}
			if args.ProjectID != "" && args.ProjectID != target.auth.ProjectID {
				return "", ErrRouterReadCrossProject
			}
			if args.TaskID != "" && args.TaskID != e.brief.Task.ID {
				return "", ErrRouterReadCrossProject
			}
			kind := strings.TrimSpace(args.Kind)
			if kind == "" {
				kind = "scope"
			}
			switch kind {
			case "scope":
				return marshalRouterToolJSON(map[string]any{
					"kind":               "scope",
					"project_id":         target.auth.ProjectID,
					"root_id":            target.auth.RootID,
					"task_id":            e.brief.Task.ID,
					"adapter":            target.adapter,
					"file_max_bytes":     routerReadFileMaxBytes,
					"log_max_bytes":      routerReadLogMaxBytes,
					"git_diff_max_bytes": routerReadGitDiffMaxBytes,
					"arbitrary_command":  false,
					"write":              false,
				})
			case "task":
				question := map[string]any{
					"kind":    "task",
					"task_id": e.brief.Task.ID,
					"root_id": e.brief.Task.RootID,
					"name":    e.brief.Task.Name,
					"status":  e.brief.Task.Status,
				}
				if e.store == nil {
					return "", errors.New("task store unavailable")
				}
				task, err := e.store.GetTask(ctx, e.brief.Task.ID)
				if err != nil {
					return "", fmt.Errorf("load task: %w", err)
				}
				if task.RootID != target.auth.RootID {
					return "", ErrRouterReadCrossProject
				}
				question["create_worktree"] = task.CreateWorktree
				question["worktree_present"] = worktreeDirUsable(strings.TrimSpace(task.WorktreePath))
				return marshalRouterToolJSON(question)
			case "worktree":
				if e.store == nil {
					return "", errors.New("task store unavailable")
				}
				task, err := e.store.GetTask(ctx, e.brief.Task.ID)
				if err != nil {
					return "", fmt.Errorf("load task: %w", err)
				}
				if task.RootID != target.auth.RootID {
					return "", ErrRouterReadCrossProject
				}
				var wt any
				if path := strings.TrimSpace(task.WorktreePath); path != "" {
					wt = map[string]any{
						"path":    path,
						"branch":  task.WorktreeBranch,
						"present": worktreeDirUsable(path),
					}
				}
				return marshalRouterToolJSON(map[string]any{
					"kind":                 "worktree",
					"task_id":              task.ID,
					"root_id":              task.RootID,
					"create_worktree":      task.CreateWorktree,
					"main_session_present": e.brief.Task.MainSessionPresent,
					"worktree":             wt,
				})
			default:
				return "", fmt.Errorf("unsupported resource kind %q (want scope|worktree|task)", kind)
			}
		},
	}
}
