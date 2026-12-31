package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"mindfs/server/internal/actionclass/classify"
)

// Only the gateway or a verified user turn supplies the request identity and
// original text. No destination-side grant or approval fields are accepted.
type ProjectPeerWrite struct {
	Agent     string  `json:"agent,omitempty"`
	Model     string  `json:"model,omitempty"`
	Effort    *string `json:"effort,omitempty"`
	Input     string  `json:"input,omitempty"`
	Name      string  `json:"name,omitempty"`
	Goal      string  `json:"goal,omitempty"`
	Sequence  int     `json:"task_seq,omitempty"`
	Worktree  bool    `json:"create_worktree,omitempty"`
	RequestID string  `json:"request_id,omitempty"`
}

func (w *ProjectPeerWrite) Action() string {
	if w == nil {
		return string(classify.ActionProjectRouterStatus)
	}
	if w.Agent != "" || w.Model != "" || w.Effort != nil {
		if (w.Agent != "codex" && w.Agent != "claude") || strings.TrimSpace(w.Model) == "" || w.Input != "" || w.Name != "" || w.Goal != "" || w.RequestID != "" || w.Sequence != 0 || w.Worktree {
			return ""
		}
		return string(classify.ActionProjectRouterSelect)
	}
	if strings.TrimSpace(w.Input) == "" || strings.TrimSpace(w.RequestID) == "" || w.RequestID != strings.TrimSpace(w.RequestID) || len(w.RequestID) > 128 || w.Sequence < 0 || utf8.RuneCountInString(w.Name) > 120 || strings.ContainsAny(w.Name, "\r\n\x00") || utf8.RuneCountInString(w.Goal) > 4000 {
		return ""
	}
	return string(classify.ActionProjectRouterCreate)
}

type ProjectPeerWriter func(context.Context, *ProjectContextTurn, string, string, ProjectPeerWrite, func(context.Context) error) ([]byte, error)

func (s *Service) SetProjectPeerWriter(fn ProjectPeerWriter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projectPeerWriter = fn
}
func (s *Service) peerWriter() ProjectPeerWriter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projectPeerWriter
}

func (e *routerToolEnv) projectPeerWrites(turn *ProjectContextTurn, msg ProjectDialogMessage) []RouterToolSpec {
	var tools []RouterToolSpec
	for _, create := range []bool{true, false} {
		name, desc := "project_peer_select", "用户要求时，修改本节点或已连接节点目标项目的下轮 Agent 和模型。"
		text := map[string]any{"type": "string"}
		props := map[string]any{"node": text, "root": text}
		required := []string{"node", "root"}
		if create {
			name, desc = "project_peer_create_task", "在本节点或已连接节点的目标项目建卡。明确填写本卡标题与 goal；goal 为空时标题作为卡片输入。独立任务使用不同的 task_seq，重试保留所有参数。"
			props["name"], props["goal"], props["task_seq"], props["create_worktree"] = text, text, map[string]any{"type": "integer", "minimum": 0}, map[string]any{"type": "boolean"}
			required = append(required, "name", "task_seq")
		} else {
			props["agent"], props["model"], props["effort"] = text, text, text
			required = append(required, "agent", "model")
		}
		tools = append(tools, RouterToolSpec{Name: name, Action: name, Class: RouterToolWrite, Object: RouterToolNode, Mutability: RouterToolMutable, Description: desc, InputSchema: objectSchema(props, required), Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var in struct {
				Node string `json:"node"`
				Root string `json:"root"`
				ProjectPeerWrite
			}
			var fields map[string]json.RawMessage
			if err := decodeRouterReadArgs(raw, &in); err != nil {
				return "", err
			}
			if json.Unmarshal(raw, &fields) != nil {
				return "", ErrProjectActionSubmitInvalid
			}
			for k := range fields {
				if props[k] == nil {
					return "", ErrProjectActionSubmitInvalid
				}
			}
			for _, k := range required {
				if len(fields[k]) == 0 || string(fields[k]) == "null" {
					return "", ErrProjectActionSubmitInvalid
				}
			}
			if strings.TrimSpace(in.Node) == "" || strings.TrimSpace(in.Root) == "" || !(turn.LiveProjectOwner(ctx) || workspaceTaskRequest(msg) && turn.CanCreateProjectTask()) || turn.TurnID != "dialog:"+msg.ID {
				return "", ErrProjectActionSubmitInvalid
			}
			if create {
				if strings.TrimSpace(in.Name) == "" {
					return "", ErrProjectActionSubmitInvalid
				}
				in.RequestID = msg.ID
				if workspaceTaskRequest(msg) {
					in.Input = msg.Body
				} else {
					in.Input = strings.TrimSpace(in.Goal)
					if in.Input == "" {
						in.Input = strings.TrimSpace(in.Name)
					}
				}
			}
			if in.Action() == "" {
				return "", ErrProjectActionSubmitInvalid
			}
			turn.actionMu.Lock()
			defer turn.actionMu.Unlock()
			check := func(call context.Context) error {
				if err := turn.ValidateToolCall(call, name); err != nil {
					return err
				}
				_, err := e.routerReadTargetForTurn()
				return err
			}
			if err := check(ctx); err != nil {
				return "", err
			}
			fn := turn.holder.service.peerWriter()
			if fn == nil {
				return "", errors.New("project peer unavailable")
			}
			out, err := fn(ctx, turn, in.Node, in.Root, in.ProjectPeerWrite, check)
			return string(out), err
		}})
	}
	return tools
}
