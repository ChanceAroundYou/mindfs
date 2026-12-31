package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// ProjectSessionReviewWrite is the tool-side request: node, root, the exact
// session ID (never a display name) and the review request text. The server
// side resolves and verifies every identity before anything is registered or
// delivered.
type ProjectSessionReviewWrite struct {
	Node    string `json:"node"`
	Root    string `json:"root"`
	Session string `json:"session"`
	Input   string `json:"input"`
}

// ProjectSessionReviewWriter is implemented server-side (api package). messageID
// is the current dialog message ID — the stable origin of the request number,
// so a retry of the same user message keeps one request number.
type ProjectSessionReviewWriter func(context.Context, *ProjectContextTurn, ProjectSessionReviewWrite, string, func(context.Context) error) ([]byte, error)

func (s *Service) SetProjectSessionReviewWriter(fn ProjectSessionReviewWriter) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projectSessionReviewWriter = fn
}

func (s *Service) projectSessionReviewWriterFn() ProjectSessionReviewWriter {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projectSessionReviewWriter
}

// ValidateProjectSessionReviewSource requires the actual active turn owned by
// this service. No request field can manufacture this capability.
func (s *Service) ValidateProjectSessionReviewSource(ctx context.Context, turn *ProjectContextTurn, tool string) error {
	current, ok := ProjectContextTurnFromContext(ctx)
	if s == nil || !ok || current != turn || turn == nil || turn.holder == nil || turn.holder.service != s ||
		turn.ContextKey != ProjectMainContextKey || turn.TaskID != "" {
		return ErrProjectContextTurnInactive
	}
	return turn.ValidateToolCall(ctx, tool)
}

func (e *routerToolEnv) projectSessionReview(turn *ProjectContextTurn, msg ProjectDialogMessage) RouterToolSpec {
	return RouterToolSpec{Name: "project_session_review", Action: "project_session_review",
		Class: RouterToolWrite, Object: RouterToolNode, Mutability: RouterToolMutable,
		Description: "向本节点普通会话或当前项目的受管活动 Worker 发送审阅请求并返回回执。跨节点只允许已有显式同项目 ProjectRef 映射的受管活动 Worker。session 必须是精确会话 ID，不是显示名称；审阅回信沿用原号，收到回信不表示任务已执行。重试沿用原请求号，不会重复投递。",
		InputSchema: objectSchema(map[string]any{
			"node":    map[string]any{"type": "string", "minLength": 1},
			"root":    map[string]any{"type": "string", "minLength": 1},
			"session": map[string]any{"type": "string", "minLength": 1},
			"input":   map[string]any{"type": "string", "minLength": 1},
		}, []string{"node", "root", "session", "input"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			props := map[string]any{"node": map[string]any{}, "root": map[string]any{}, "session": map[string]any{}, "input": map[string]any{}}
			var in ProjectSessionReviewWrite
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
			for k := range props {
				if len(fields[k]) == 0 || string(fields[k]) == "null" {
					return "", ErrProjectActionSubmitInvalid
				}
			}
			if strings.TrimSpace(in.Node) == "" || strings.TrimSpace(in.Root) == "" ||
				strings.TrimSpace(in.Session) == "" || strings.TrimSpace(in.Input) == "" ||
				(!workspaceTaskRequest(msg) && !turn.LiveProjectOwner(ctx)) || turn.TurnID != "dialog:"+msg.ID {
				return "", ErrProjectActionSubmitInvalid
			}
			service := turn.holder.service
			if service == nil || service.projectSessionReviewWriterFn() == nil {
				return "", errors.New("project session review unavailable")
			}
			turn.actionMu.Lock()
			defer turn.actionMu.Unlock()
			check := func(call context.Context) error {
				if err := turn.ValidateToolCall(call, "project_session_review"); err != nil {
					return err
				}
				_, err := e.routerReadTargetForTurn()
				return err
			}
			if err := check(ctx); err != nil {
				return "", err
			}
			fn := service.projectSessionReviewWriterFn()
			if fn == nil {
				return "", errors.New("project session review unavailable")
			}
			out, err := fn(ctx, turn, in, msg.ID, check)
			if err != nil {
				return "", err
			}
			if !json.Valid(out) {
				return "", errors.New("invalid project session review response")
			}
			return string(out), nil
		}}
}

func (e *routerToolEnv) projectSessionReviewStatus(turn *ProjectContextTurn) RouterToolSpec {
	return RouterToolSpec{Name: "project_session_review_status", Action: "project_session_review_status",
		Class: RouterToolRead, Object: RouterToolNode, Mutability: RouterToolReadOnly,
		Description: "按原请求号查登记、送达、回复与执行。远端请求另列目标和 peer_delivery，unavailable 表示无法核实，勿重发。执行没有证据时保持未知，回复不等于执行。",
		InputSchema: objectSchema(map[string]any{"request_id": map[string]any{"type": "string", "minLength": 1}}, []string{"request_id"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var in struct {
				RequestID string `json:"request_id"`
			}
			if err := decodeRouterReadArgs(raw, &in); err != nil {
				return "", err
			}
			trimmed := strings.TrimSpace(in.RequestID)
			if trimmed == "" || trimmed != in.RequestID || len(trimmed) > 128 {
				return "", ErrProjectActionSubmitInvalid
			}
			service := turn.holder.service
			if service == nil {
				return "", errors.New("project session review unavailable")
			}
			if err := service.ValidateProjectSessionReviewSource(ctx, turn, "project_session_review_status"); err != nil {
				return "", err
			}
			if _, err := e.routerReadTargetForTurn(); err != nil {
				return "", err
			}
			status, err := service.ProjectSessionReviewStatus(ctx, turn.Ref.RootID, trimmed)
			if err != nil {
				return "", err
			}
			if status.RootID != turn.Ref.RootID || status.NodeID != turn.Ref.NodeID || status.ProjectID != turn.Ref.ProjectID {
				return "", ErrProjectSessionReviewNotFound
			}
			out, err := json.Marshal(status)
			if err != nil {
				return "", err
			}
			return string(out), nil
		}}
}
