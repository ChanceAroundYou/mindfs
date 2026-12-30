package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router P2 项目主对话只读接线（G-WTQ）。
//
// 项目主对话不预建空 Task，也不使用虚假 task_id。只读能力由可信服务侧注入
// （SetProjectDialogReadGrant），未注入时默认关闭。注入后，RunProjectDialogTurn
// 通过 2a 的项目上下文回合把 2c 固定只读工具交给当轮 Agent。

// ProjectDialogReadGrant 是一次可信服务侧注入的项目主对话只读授权。
// MandateGeneration / DecisionVersion 只在授权来源解析时填写，用于区分同内容
// 的重签：撤销或重签后旧工具回调即使看到相同字段也不能复活。
type ProjectDialogReadGrant struct {
	WorkspaceOwner    bool // 仅由可信来源在核实当前工作台身份后设置。
	ActorID           string
	ProjectID         string
	RootID            string
	RootInstance      string
	Revision          int64
	RootPath          string
	Capability        RouterReadCapability
	ExpiresAt         time.Time
	MandateGeneration int64
	DecisionVersion   int64
}

// ProjectDialogReadGrantRequest 是服务侧从受管身份和项目归属解析
// 单项目只读授权的输入。它只承载已核对的上下文事实，不是权限凭证。
type ProjectDialogReadGrantRequest struct {
	ProjectID  string
	ContextKey string
	OwnerID    string
	TaskID     string
	RootID     string
	RootPath   string
	Ref        projectref.ProjectRef
	Adapter    string
}

// ProjectDialogReadGrantSource 由装配层按项目解析可信只读授权；返回值必须
// 同时经过当前项目映射、负责人索引、决定版本和适配器能力校验。
type ProjectDialogReadGrantSource interface {
	ResolveProjectDialogReadGrant(ctx context.Context, req ProjectDialogReadGrantRequest) (*ProjectDialogReadGrant, error)
}

// ProjectDialogReadCapabilityProvider 返回某个 Router 适配器逐项验证后的能力。
// 未装配提供者时能力不可用，调用方必须按拒绝处理，不得自行合成已验证能力。
type ProjectDialogReadCapabilityProvider interface {
	ProjectDialogReadCapability(ctx context.Context, adapter string) (RouterReadCapability, error)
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

// SetProjectDialogReadGrantSource 装配生产授权来源。来源按每次核对动态解析；
// nil 清除来源，服务回到仅显式静态授权（默认关闭）的旧行为。
func (s *Service) SetProjectDialogReadGrantSource(source ProjectDialogReadGrantSource) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialogGrantSource = source
}

func (s *Service) projectDialogReadGrantSource() ProjectDialogReadGrantSource {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dialogGrantSource
}

func (s *Service) projectDialogReadGrantRequest(c ProjectContext, rootPath string) ProjectDialogReadGrantRequest {
	return ProjectDialogReadGrantRequest{
		ProjectID: c.ProjectID, ContextKey: c.ContextKey, OwnerID: c.OwnerID,
		TaskID: c.TaskID, RootID: c.RootID, RootPath: rootPath, Ref: c.Ref,
		Adapter: strings.TrimSpace(s.ProjectRouterConfig(c.Ref).Agent),
	}
}

func (s *Service) resolveProjectDialogReadGrant(ctx context.Context,
	req ProjectDialogReadGrantRequest) (*ProjectDialogReadGrant, error) {
	source := s.projectDialogReadGrantSource()
	if source == nil {
		return nil, fmt.Errorf("%w: project dialog read grant source unavailable", ErrRouterReadUnauthorized)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	grant, err := source.ResolveProjectDialogReadGrant(ctx, req)
	if err != nil {
		return nil, err
	}
	if grant == nil {
		return nil, fmt.Errorf("%w: project dialog read grant source returned no grant", ErrRouterReadUnauthorized)
	}
	return grant, nil
}

func projectDialogReadGrantMatches(grant ProjectDialogReadGrant, projectID string, ref projectref.ProjectRef) bool {
	if strings.TrimSpace(grant.ActorID) == "" || strings.TrimSpace(grant.RootPath) == "" {
		return false
	}
	if grant.ProjectID != strings.TrimSpace(projectID) ||
		grant.RootInstance != strings.TrimSpace(ref.RootInstance) {
		return false
	}
	if grant.RootID != "" && grant.RootID != strings.TrimSpace(ref.RootID) {
		return false
	}
	if grant.Revision > 0 && grant.Revision != ref.Revision {
		return false
	}
	return true
}

func sameProjectDialogReadGrant(a, b ProjectDialogReadGrant) bool {
	return a.ActorID == b.ActorID && a.ProjectID == b.ProjectID &&
		a.RootID == b.RootID && a.RootInstance == b.RootInstance &&
		a.Revision == b.Revision && a.RootPath == b.RootPath &&
		a.ExpiresAt.Equal(b.ExpiresAt) && a.MandateGeneration == b.MandateGeneration &&
		a.WorkspaceOwner == b.WorkspaceOwner &&
		(a.DecisionVersion == b.DecisionVersion || (a.WorkspaceOwner && a.ExpiresAt.IsZero())) &&
		a.Capability.Adapter == b.Capability.Adapter &&
		a.Capability.Verified == b.Capability.Verified &&
		a.Capability.ToolPolicyEnforced == b.Capability.ToolPolicyEnforced &&
		a.Capability.WorkingDirectoryIsolated == b.Capability.WorkingDirectoryIsolated &&
		a.Capability.BuiltinToolsDisabled == b.Capability.BuiltinToolsDisabled &&
		a.Capability.ExternalToolsDisabled == b.Capability.ExternalToolsDisabled
}

// projectDialogToolSpecs 绑定主对话读取工具。按原始消息和负责人身份或审批通道绑定建卡工具。
// 仅在服务侧注入了匹配当前项目/根实例/当前根路径且未过期的授权后才启用；
// 未装配授权来源且没有静态授权时返回 nil,nil（默认关闭）；来源缺失、
// 未授权、撤销或过期时返回明确拒绝错误。
func (s *Service) projectDialogToolSpecs(ctx context.Context, turn *ProjectContextTurn, msg ProjectDialogMessage, input *ProjectContextRunInput) ([]RouterToolSpec, error) {
	if turn == nil {
		return nil, fmt.Errorf("%w: project dialog read turn required", ErrRouterReadUnauthorized)
	}
	rootID := strings.TrimSpace(turn.RootID)
	ref := turn.Ref
	if rootID == "" || strings.TrimSpace(ref.RootID) != rootID {
		return nil, ErrRouterReadCrossProject
	}
	loadRoot := func() (string, error) {
		if s.Roots == nil {
			return "", errors.New("project dialog read roots unavailable")
		}
		root, err := s.Roots.GetRoot(rootID)
		if err != nil {
			return "", fmt.Errorf("project dialog read root: %w", err)
		}
		return root.RootPath, nil
	}
	resolveCurrent := func() (*ProjectDialogReadGrant, error) {
		rootPath, err := loadRoot()
		if err != nil {
			return nil, err
		}
		req := ProjectDialogReadGrantRequest{
			ProjectID: turn.ProjectID, ContextKey: turn.ContextKey, OwnerID: turn.OwnerID,
			TaskID: turn.TaskID, RootID: rootID, RootPath: rootPath, Ref: ref,
			Adapter: strings.TrimSpace(s.ProjectRouterConfig(turn.Ref).Agent),
		}
		return s.resolveProjectDialogReadGrant(context.Background(), req)
	}
	var initial ProjectDialogReadGrant
	var legacyGrant *ProjectDialogReadGrant
	source := s.projectDialogReadGrantSource()
	if source == nil {
		legacyGrant = s.projectDialogReadGrant()
		if legacyGrant == nil {
			return nil, nil
		}
		initial = *legacyGrant
	} else {
		grant, err := resolveCurrent()
		if err != nil {
			return nil, err
		}
		if !projectDialogReadGrantMatches(*grant, ref.ProjectID, ref) {
			return nil, fmt.Errorf("%w: project dialog read grant does not match turn", ErrRouterReadUnauthorized)
		}
		initial = *grant
	}
	currentGrant := func() (*ProjectDialogReadGrant, error) {
		if source == nil {
			if s.projectDialogReadGrant() != legacyGrant {
				return nil, ErrRouterReadUnauthorized
			}
			return legacyGrant, nil
		}
		grant, err := resolveCurrent()
		if err != nil {
			return nil, err
		}
		if !sameProjectDialogReadGrant(initial, *grant) {
			return nil, ErrRouterReadUnauthorized
		}
		return grant, nil
	}
	check := func() (*routerReadTarget, error) {
		grant, err := currentGrant()
		if err != nil {
			return nil, err
		}
		if !projectDialogReadGrantMatches(*grant, ref.ProjectID, ref) {
			return nil, ErrRouterReadUnauthorized
		}
		rootPath, err := loadRoot()
		if err != nil {
			return nil, err
		}
		if filepath.Clean(rootPath) != filepath.Clean(strings.TrimSpace(grant.RootPath)) {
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
				ProjectID:  grant.ProjectID,
				RootID:     rootID,
				RootPath:   grant.RootPath,
			},
			Capability: grant.Capability,
		}
		return boundary.authorizeProjectRoot()
	}
	target, err := check()
	if err != nil {
		return nil, err
	}
	owner := source != nil && initial.WorkspaceOwner && initial.ExpiresAt.IsZero() && turn.ContextKey == ProjectMainContextKey && turn.TaskID == ""
	turn.liveProjectTargets = owner && workspaceTaskRequest(msg)
	env := &routerToolEnv{projectReadTarget: check}
	tools := env.projectDialogReadTools()
	if s.ProjectTaskIntake != nil && turn.ContextKey == ProjectMainContextKey && turn.TaskID == "" {
		input.observationCheck = check
		tools = append(tools, env.projectFindFiles(), env.projectSearchCode(), env.projectGitInspect())
		for i := range tools {
			tools[i] = scopeProjectRead(tools[i], turn, env)
		}
		if owner {
			tools = append(tools, scopeReadTarget(env.projectReadOnlyShell(), turn, env, (*routerToolEnv).projectReadOnlyShell))
		}
		tools = append(tools, env.projectListAttachments(turn, msg), env.projectMediaTool(turn, msg, "router_read_attachment"), scopeProjectMedia(env, turn, msg, "router_read_resource"), scopeProjectMedia(env, turn, msg, "router_browser_inspect"))
		if target.adapter == "codex" || target.adapter == "claude" {
			tools = append(tools, scopeProjectMedia(env, turn, msg, "router_view_image"))
		}
		tools = append(tools, env.projectTasks(turn), env.projectInspect(turn), env.projectValidateRunflow())
		if s.routerTranscriptReader() != nil {
			bound := map[string]*ProjectDialogActionPilot{}
			for _, id := range s.pilotTasks(ctx, rootID) {
				p := s.taskPilot(rootID, id)
				if p != nil && s.taskPilotStatus(ctx, projectDialogMainBinding(turn), id).Eligible {
					bound[id] = p
				}
			}
			if len(bound) > 0 || turn.liveProjectTargets {
				tools = append(tools, env.projectNodeSession(turn, bound))
			}
		}
		origin := msg
		if owner && msg.Origin == ProjectDialogOriginEvent {
			origin, _ = turn.holder.eventIntakeOrigin(ctx, projectDialogMainBinding(turn), msg, false)
		}
		if workspaceTaskRequest(origin) && (owner || s.ApprovalCreator() != nil) && s.ApprovalUser() != "" {
			turn.canCreate = true
			tools = append(tools, env.projectCreateTask(turn, msg))
		}
	}
	if s.projectPeerReader() != nil && turn.ContextKey == ProjectMainContextKey && turn.TaskID == "" {
		tools = append(tools, env.projectPeerStatus(turn))
		if turn.CanCreateProjectTask() && workspaceTaskRequest(msg) && s.peerWriter() != nil {
			tools = append(tools, env.projectPeerWrites(turn, msg)...)
		}
	}
	if s.projectSessionReviewWriterFn() != nil && turn.ContextKey == ProjectMainContextKey && turn.TaskID == "" {
		tools = append(tools, env.projectSessionReviewStatus(turn))
		// Local owners can collaborate even when task intake is offline.
		// Preserve the narrower existing path for delegated projects.
		if workspaceTaskRequest(msg) && (owner || turn.CanCreateProjectTask()) {
			tools = append(tools, env.projectSessionReview(turn, msg))
		}
	}
	tools = turn.bindArchive(ctx, target.adapter, tools, check)
	if owner {
		// Only reads actually bound to this turn may survive an unrelated decision.
		// The dynamic grant and context binding are checked again on every such call.
		reads := map[string]bool{"router_capabilities": input.observationCheck != nil}
		for _, tool := range tools {
			if tool.Class == RouterToolRead && tool.Mutability == RouterToolReadOnly {
				reads[tool.Name] = true
			}
		}
		turn.mu.Lock()
		turn.ownerReadCheck = func(name string) (bool, error) {
			if !reads[name] {
				return false, nil
			}
			_, err := check()
			return true, err
		}
		turn.mu.Unlock()
	}
	for i := range tools {
		handler, name := tools[i].Handler, tools[i].Name
		if handler == nil {
			continue
		}
		tools[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			if bound, ok := ProjectContextTurnFromContext(ctx); !ok || bound != turn {
				return "", ErrProjectContextTurnInactive
			}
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
	tools := []RouterToolSpec{
		e.readFileTool(),
		e.readLogTool(),
		e.readGitDiffTool(),
	}
	// Project turns bypass the task registry that normally fills mutability.
	for i := range tools {
		tools[i].Mutability = RouterToolMutability(tools[i].Class)
	}
	return tools
}
