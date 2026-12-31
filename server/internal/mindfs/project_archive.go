package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/types"
)

// Only the project main dialog can opt in. A task, workflow, verifier or a
// tool-less turn never acquires this reader by sharing a runtime or a name.
func (t *ProjectContextTurn) ProjectArchive() *fold.TurnArchive { return t.archive }

func (t *ProjectContextTurn) bindArchive(ctx context.Context, adapter string, tools []RouterToolSpec, check func() (*routerReadTarget, error)) []RouterToolSpec {
	if t.ContextKey != ProjectMainContextKey || t.TaskID != "" || t.SessionKey != ProjectContextSessionKey(t.ProjectID, t.ContextKey) || (adapter != "claude" && adapter != "codex") {
		return tools
	}
	host, ok := t.holder.agent().(interface{ ProjectCompactEnabled(string) bool })
	if !ok || !host.ProjectCompactEnabled(adapter) {
		return tools
	}
	prefix := ""
	if adapter == "claude" {
		prefix = types.RouterToolPrefix
	}
	binding := projectDialogMainBinding(t)
	valid := func() bool {
		if ctx.Err() != nil || t.SessionKey != binding.SessionKey || projectDialogMainBinding(t) != binding || t.ValidateToolCall(ctx, types.ProjectArchiveReader) != nil {
			return false
		}
		if verifyProjectTurnBindingForReplay(ctx, t.holder.taskStore(), t, true) != nil {
			return false
		}
		current, err := check()
		return err == nil && current != nil && current.adapter == adapter
	}
	a := fold.NewGuardedTurnArchive(prefix+types.ProjectArchiveReader, valid)
	t.archive = a
	for i, spec := range tools {
		if spec.Handler == nil || spec.Class != RouterToolRead || spec.Name == "router_view_image" || spec.Name == "project_peer_status" {
			continue
		}
		tools[i].Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			text, err := spec.Handler(ctx, raw)
			if err == nil {
				a.Record(prefix+spec.Name, text)
			}
			return text, err
		}
	}
	return append(tools, projectArchiveTool(a))
}

func projectArchiveTool(a *fold.TurnArchive) RouterToolSpec {
	return RouterToolSpec{Name: types.ProjectArchiveReader, Class: RouterToolRead, Mutability: RouterToolReadOnly, Object: RouterToolTask, Action: "read_turn_archive",
		Description: "仅按本回合折叠卡的 archive_id 分段取回工具原文，不接受文件路径。offset 和 max_bytes 按 UTF-8 字节计，截断时用 next_offset 继续。",
		InputSchema: objectSchema(map[string]any{
			"archive_id": map[string]any{"type": "string", "minLength": 1},
			"offset":     map[string]any{"type": "integer", "minimum": 0},
			"max_bytes":  map[string]any{"type": "integer", "minimum": 1, "maximum": routerReadFileMaxBytes},
		}, []string{"archive_id"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				ID     string `json:"archive_id"`
				Offset int    `json:"offset"`
				Max    int    `json:"max_bytes"`
			}
			args.Max = 8192
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			if ctx.Err() != nil || a == nil || !a.Ready() {
				return "", ErrRouterReadUnauthorized
			}
			text, ok := a.Read(args.ID)
			if !ok {
				return "", ErrRouterReadUnauthorized
			}
			if args.Offset < 0 || args.Offset >= len(text) || !utf8.RuneStart(text[args.Offset]) || args.Max < 1 || args.Max > routerReadFileMaxBytes {
				return "", errors.New("invalid archive range")
			}
			end := min(args.Offset+args.Max, len(text))
			for end < len(text) && !utf8.RuneStart(text[end]) {
				end--
			}
			if end == args.Offset {
				return "", errors.New("max_bytes too small for character")
			}
			a.NoteRead(args.ID, args.Offset, args.Max)
			return marshalRouterToolJSON(map[string]any{"content": text[args.Offset:end], "offset": args.Offset, "next_offset": end, "truncated": end < len(text), "size": len(text)})
		}}
}
