package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router P2 项目主对话只读接线（G-WTQ）。
//
// 项目主对话不创建 Task，也不使用虚假 task_id；只读能力由可信服务侧注入
// （SetProjectDialogReadGrant），未注入时默认关闭。注入后，RunProjectDialogTurn
// 通过 2a 的项目上下文回合把 2c 固定只读工具交给当轮 Agent。

// ProjectDialogReadGrant 是一次可信服务侧注入的项目主对话只读授权。
type ProjectDialogReadGrant struct {
	ActorID      string
	ProjectID    string
	RootInstance string
	RootPath     string
	Capability   RouterReadCapability
	ExpiresAt    time.Time
}

// 每次设置都创建独立快照。撤销后即使重新授权相同内容，旧回调也不能复用。
func (s *Service) SetProjectDialogReadGrant(grant *ProjectDialogReadGrant) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant == nil {
		s.dialogGrant = nil
		return
	}
	snapshot := *grant
	s.dialogGrant = &snapshot
}

func (s *Service) projectDialogReadGrant() *ProjectDialogReadGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dialogGrant
}

func projectDialogReadGrantMatches(grant ProjectDialogReadGrant, projectID string, ref projectref.ProjectRef) bool {
	if strings.TrimSpace(grant.ActorID) == "" || strings.TrimSpace(grant.RootPath) == "" {
		return false
	}
	return grant.ProjectID == projectID && grant.RootInstance == strings.TrimSpace(ref.RootInstance)
}

// projectDialogReadToolSpecs 返回项目主对话回合可用的固定只读工具。
// 仅在服务侧注入了匹配当前项目/根实例/当前根路径且未过期的授权后才启用；
// 未注入或不匹配时返回 nil,nil（默认关闭，不把缺口伪装成工具错误）。
func (s *Service) projectDialogReadToolSpecs(turn *ProjectContextTurn) ([]RouterToolSpec, error) {
	grant := s.projectDialogReadGrant()
	if grant == nil {
		return nil, nil
	}
	check := func() (*routerReadTarget, error) {
		if s.projectDialogReadGrant() != grant {
			return nil, ErrRouterReadUnauthorized
		}
		rootID, ref := turn.RootID, turn.Ref
		rootID = strings.TrimSpace(rootID)
		if rootID == "" || strings.TrimSpace(ref.RootID) != rootID {
			return nil, ErrRouterReadCrossProject
		}
		if !projectDialogReadGrantMatches(*grant, ref.ProjectID, ref) {
			return nil, ErrRouterReadUnauthorized
		}
		root, err := s.Roots.GetRoot(rootID)
		if err != nil {
			return nil, fmt.Errorf("project dialog read root: %w", err)
		}
		if filepath.Clean(root.RootPath) != filepath.Clean(strings.TrimSpace(grant.RootPath)) {
			return nil, ErrRouterReadCrossProject
		}
		if !grant.ExpiresAt.IsZero() && !time.Now().UTC().Before(grant.ExpiresAt.UTC()) {
			return nil, ErrRouterReadUnauthorized
		}
		boundary := &RouterReadBoundary{
			Authorization: RouterReadAuthorization{
				Authorized: true,
				ExpiresAt:  grant.ExpiresAt,
				ActorID:    grant.ActorID,
				ProjectID:  ref.ProjectID,
				RootID:     rootID,
				RootPath:   grant.RootPath,
			},
			Capability: grant.Capability,
		}
		return boundary.authorizeProjectRoot()
	}
	if _, err := check(); err != nil {
		return nil, err
	}
	env := &routerToolEnv{projectReadTarget: check}
	tools := env.projectDialogReadTools()
	for i := range tools {
		handler, name := tools[i].Handler, tools[i].Name
		tools[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := turn.ValidateToolCall(ctx, name); err != nil {
				return "", err
			}
			return handler(ctx, args)
		}
	}
	return tools, nil
}

// projectDialogReadTools 只暴露不依赖 Task/会话存储的固定只读工具。
// 项目主对话没有 Task 上下文，也不允许通过 read_session/read_resource 访问任务会话。
func (e *routerToolEnv) projectDialogReadTools() []RouterToolSpec {
	return []RouterToolSpec{
		e.readFileTool(),
		e.readLogTool(),
		e.readGitDiffTool(),
	}
}
