package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type projectPeerReadPathKey struct{}

func ProjectPeerReadPathFromContext(ctx context.Context) string {
	path, _ := ctx.Value(projectPeerReadPathKey{}).(string)
	return path
}

type ProjectPeerStatusReader func(context.Context, *ProjectContextTurn, string, string, func(context.Context) error) ([]byte, error)

func (s *Service) SetProjectPeerStatusReader(reader ProjectPeerStatusReader) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projectPeerStatusReader = reader
}
func (s *Service) projectPeerReader() ProjectPeerStatusReader {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projectPeerStatusReader
}

// ValidateProjectPeerSource requires the actual active turn owned by this
// service. No request field can manufacture this capability.
func (s *Service) ValidateProjectPeerSource(ctx context.Context, turn *ProjectContextTurn) error {
	current, ok := ProjectContextTurnFromContext(ctx)
	if s == nil || !ok || current != turn || turn == nil || turn.holder == nil || turn.holder.service != s || turn.ContextKey != ProjectMainContextKey || turn.TaskID != "" {
		return ErrProjectContextTurnInactive
	}
	return turn.ValidateToolCall(ctx, "project_peer_status")
}

func (s *Service) RecheckProjectPeerSource(ctx context.Context, turn *ProjectContextTurn) error {
	if s == nil || turn == nil || turn.holder == nil || turn.holder.service != s || turn.ContextKey != ProjectMainContextKey || turn.TaskID != "" {
		return ErrProjectContextTurnInactive
	}
	return turn.ValidateToolCall(ctx, "project_peer_status")
}

func (e *routerToolEnv) projectPeerStatus(turn *ProjectContextTurn, msg ProjectDialogMessage) RouterToolSpec {
	return RouterToolSpec{Name: "project_peer_status", Class: RouterToolRead, Mutability: RouterToolReadOnly, Object: RouterToolNode, Action: "project_peer_status",
		Description: "查询本节点或已连接节点上可读取的项目工作台状态。path 可读取本节点另一项目内不超过 16384 字节的普通文档，超限不支持续读；node 和 root 必须是目标节点及其项目根。",
		InputSchema: objectSchema(map[string]any{"node": map[string]any{"type": "string", "minLength": 1}, "root": map[string]any{"type": "string", "minLength": 1}, "path": map[string]any{"type": "string", "minLength": 1}}, []string{"node", "root"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if turn == nil || turn.holder == nil || turn.holder.service == nil || turn.holder.service.projectPeerReader() == nil {
				return "", errors.New("project peer status unavailable")
			}
			service := turn.holder.service
			if err := service.ValidateProjectPeerSource(ctx, turn); err != nil {
				return "", err
			}
			var in struct {
				Node string `json:"node"`
				Root string `json:"root"`
				Path string `json:"path"`
			}
			if err := decodeRouterReadArgs(raw, &in); err != nil {
				return "", err
			}
			if in.Node == "" || strings.TrimSpace(in.Node) != in.Node || in.Root == "" || strings.TrimSpace(in.Root) != in.Root {
				return "", errors.New("node and root required")
			}
			if in.Path != "" {
				if !workspaceTaskRequest(msg) || !turn.LiveProjectOwner(ctx) || turn.TurnID != "dialog:"+msg.ID {
					return "", ErrProjectActionSubmitInvalid
				}
				ctx = context.WithValue(ctx, projectPeerReadPathKey{}, in.Path)
			}
			sourceReadCheck := func(call context.Context) error {
				if in.Path != "" && !turn.LiveProjectOwner(call) {
					return ErrProjectContextTurnInactive
				}
				if e == nil || e.projectReadTarget == nil {
					return errors.New("project source read authorization unavailable")
				}
				_, err := e.projectReadTarget()
				return err
			}
			if err := sourceReadCheck(ctx); err != nil {
				return "", err
			}
			reader := service.projectPeerReader()
			if reader == nil {
				return "", errors.New("project peer status unavailable")
			}
			out, err := reader(ctx, turn, in.Node, in.Root, sourceReadCheck)
			if err != nil {
				return "", err
			}
			if !json.Valid(out) {
				return "", errors.New("invalid project peer response")
			}
			return string(out), nil
		}}
}
