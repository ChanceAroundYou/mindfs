package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// projectReadOnlyShell interprets a closed command grammar. Arguments are
// data for bound read tools, never a script or options passed to a process.
func (e *routerToolEnv) projectReadOnlyShell() RouterToolSpec {
	return RouterToolSpec{Name: "router_readonly_shell", Object: RouterToolTask, Action: "readonly_shell", Class: RouterToolRead, Mutability: RouterToolReadOnly,
		Description: "项目只读命令，免审批。argv 为单条命令的参数数组，返回结构化结果。支持 ls [目录]、cat 文件、head/tail -n 行数 文件、wc -l 文件、rg 字面量 [路径]、git status、git log、git show 提交哈希、git diff 文件。Linux 隔离文件快照支持 wc -w/-c 文件、git hash-object 文件、git diff --check 文件（对比空文件，检查全文空白）。相对路径，禁止脚本、管道、重定向及其他选项。大文件用 router_read_file 翻页。",
		InputSchema: objectSchema(map[string]any{"argv": map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": 512}, "minItems": 1, "maxItems": 4}}, []string{"argv"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Argv []string `json:"argv"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			a := args.Argv
			denied := errors.New("READ_ONLY_COMMAND_NOT_ALLOWED")
			if len(a) < 1 || len(a) > 4 {
				return "", denied
			}
			for _, v := range a {
				if len(v) > 512 || strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\x00\r\n|;&<>`$\\") {
					return "", denied
				}
				for _, part := range strings.Split(v, "/") {
					if strings.EqualFold(strings.TrimSpace(part), ".worktree") {
						return "", errors.New("WORKTREE_SELECTOR_REQUIRED")
					}
				}
			}
			ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			invoke := func(tool RouterToolSpec, params map[string]any) (string, error) {
				b, err := json.Marshal(params)
				if err != nil {
					return "", err
				}
				return tool.Handler(ctx, b)
			}
			arg := func(i int) string {
				if i >= len(a) {
					return ""
				}
				return a[i]
			}
			if len(a) == 3 && ((a[0] == "wc" && (a[1] == "-w" || a[1] == "-c")) || (a[0] == "git" && a[1] == "hash-object")) ||
				len(a) == 4 && a[0] == "git" && a[1] == "diff" && a[2] == "--check" {
				name := a[len(a)-1]
				if strings.HasPrefix(name, "-") {
					return "", denied
				}
				return e.projectShellCheck(ctx, strings.Join(a[:len(a)-1], " "), name)
			}
			switch a[0] {
			case "ls":
				if len(a) <= 2 && !strings.HasPrefix(arg(1), "-") {
					return invoke(e.projectFindFiles(), map[string]any{"path": arg(1)})
				}
			case "cat":
				if len(a) == 2 && !strings.HasPrefix(a[1], "-") {
					return invoke(e.readFileTool(), map[string]any{"path": a[1]})
				}
			case "rg":
				if (len(a) == 2 || len(a) == 3) && !strings.HasPrefix(a[1], "-") && !strings.HasPrefix(arg(2), "-") {
					return invoke(e.projectSearchCode(), map[string]any{"query": a[1], "path": arg(2)})
				}
			case "git":
				switch {
				case len(a) == 2 && a[1] == "status":
					return invoke(e.projectGitInspect(), map[string]any{})
				case len(a) == 2 && a[1] == "log":
					return invoke(e.projectGitInspect(), map[string]any{"history": true})
				case len(a) == 3 && a[1] == "show" && routerReadCommitPattern.MatchString(a[2]):
					return invoke(e.projectGitInspect(), map[string]any{"commit": a[2]})
				case len(a) == 3 && a[1] == "diff" && !strings.HasPrefix(a[2], "-"):
					return invoke(e.readGitDiffTool(), map[string]any{"path": a[2]})
				}
			case "head", "tail":
				if len(a) == 4 && a[1] == "-n" && !strings.HasPrefix(a[3], "-") {
					n, err := strconv.Atoi(a[2])
					if err == nil && n >= 1 && n <= 200 {
						return e.projectShellLines(a[0], a[3], n)
					}
				}
			case "wc":
				if len(a) == 3 && a[1] == "-l" && !strings.HasPrefix(a[2], "-") {
					return e.projectShellLines("wc", a[2], 0)
				}
			}
			return "", denied
		}}
}

func (e *routerToolEnv) projectShellLines(cmd, path string, n int) (string, error) {
	t, err := e.routerReadTargetForTurn()
	if err != nil {
		return "", err
	}
	p, err := t.resolvePath(path, routerReadResolveOptions{requireRegular: true})
	if err != nil {
		return "", err
	}
	f, _, err := openRouterReadBoundFile(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if len(raw) > limit {
		return "", ErrRouterReadTooLarge
	}
	text, err := decodeRouterReadText(raw, false, false)
	if err != nil {
		return "", err
	}
	if cmd == "wc" {
		return marshalRouterToolJSON(map[string]any{"path": p.Rel, "lines": strings.Count(text, "\n")})
	}
	// Redact before slicing so the first or last line cannot split a credential.
	text, redacted := redactRouterReadContent(text)
	lines := strings.SplitAfterN(text, "\n", n+1)
	if cmd == "head" {
		text = strings.Join(lines[:min(n, len(lines))], "")
	} else {
		end := len(strings.TrimSuffix(text, "\n"))
		for i := 0; i < n; i++ {
			end = strings.LastIndexByte(text[:end], '\n')
			if end < 0 {
				break
			}
		}
		text = text[end+1:]
	}
	text, truncated := truncateRouterReadContent(text, routerReadFileMaxBytes)
	return marshalRouterToolJSON(map[string]any{"path": p.Rel, "content": text, "redacted": redacted, "truncated": truncated})
}

func (e *routerToolEnv) projectShellCheck(ctx context.Context, command, name string) (string, error) {
	t, err := e.routerReadTargetForTurn()
	if err != nil {
		return "", err
	}
	p, err := t.resolvePath(name, routerReadResolveOptions{requireRegular: true})
	if err != nil {
		return "", err
	}
	f, _, err := openRouterReadBoundFile(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if len(data) > limit {
		return "", ErrRouterReadTooLarge
	}
	text, err := decodeRouterReadText(data, false, false)
	if err != nil {
		return "", err
	}
	if _, redacted := redactRouterReadContent(text); redacted {
		return "", ErrRouterReadSensitive
	}
	return checkTextSnapshot(ctx, command, text, func() error {
		current, err := e.routerReadTargetForTurn()
		if err != nil {
			return err
		}
		if current.root != t.root || current.auth != t.auth {
			return ErrRouterReadUnauthorized
		}
		return nil
	})
}
