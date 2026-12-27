package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

// G-WTQ P2 项目主对话只读授权来源（服务端装配）。
//
// 只有当前项目映射、负责人索引、本地归属、项目决定版本、有效 Router 只读委托
// 与逐项验证的适配器能力同时成立时才解析出授权。撤销、过期、换绑或任一事实
// 缺失时返回明确拒绝，绝不自动补授权，也不把启用 Router 当成授权。

// 默认关闭：未安装经验证的适配器能力来源时，只返回明确的阻塞原因。
var (
	projectDialogReadCapabilityProviderMu sync.RWMutex
	projectDialogReadCapabilityProvider   kanban.ProjectDialogReadCapabilityProvider
)

// SetProjectDialogReadCapabilityProvider 只用于替换了 RouterAgent 的隔离测试。
// 真实工作区按当前池和服务核对，不接受全局能力声明。
func SetProjectDialogReadCapabilityProvider(provider kanban.ProjectDialogReadCapabilityProvider) {
	projectDialogReadCapabilityProviderMu.Lock()
	defer projectDialogReadCapabilityProviderMu.Unlock()
	projectDialogReadCapabilityProvider = provider
}

func currentProjectDialogReadCapabilityProvider() kanban.ProjectDialogReadCapabilityProvider {
	projectDialogReadCapabilityProviderMu.RLock()
	defer projectDialogReadCapabilityProviderMu.RUnlock()
	return projectDialogReadCapabilityProvider
}

type projectDialogReadGrantSource struct {
	accountID   string
	projects    *controlsync.ProjectMap
	owners      *controlsync.ProjectOwnerIndex
	kanban      *kanban.Service
	link        kanban.ProjectPrimaryLink
	localNodeID string
	role        nodeinfo.Role
	manager     *workspaceManager
	capability  workspaceClaudeCapability
	now         func() time.Time
}

func newProjectDialogReadGrantSource(m *workspaceManager, svc *kanban.Service) kanban.ProjectDialogReadGrantSource {
	link := m.shared.projectPrimaryLink
	if link == nil && !m.Role().IsController() {
		link = unavailableProjectPrimary{}
	}
	nodeID, _ := m.NodeIdentity()
	return &projectDialogReadGrantSource{
		accountID: m.PrimaryUserID(), projects: m.shared.projectMap, owners: m.shared.projectOwnerIndex,
		capability: workspaceClaudeCapability{pool: m.shared.pool, service: svc, test: workspaceBuildTestSeam.routerAgent != nil},
		manager:    m, role: m.Role(), kanban: svc, link: link, localNodeID: strings.TrimSpace(nodeID),
	}
}

func (r *projectDialogReadGrantSource) ResolveProjectDialogReadGrant(ctx context.Context,
	req kanban.ProjectDialogReadGrantRequest) (*kanban.ProjectDialogReadGrant, error) {
	if err := r.checkTrustedFacts(ctx, req); err != nil {
		return nil, err
	}
	mandate, ownerID, currentVersion, err := r.resolveMandate(ctx, req)
	if err != nil {
		return nil, err
	}
	capability, err := r.resolveCapability(ctx, req)
	if err != nil {
		return nil, err
	}
	return &kanban.ProjectDialogReadGrant{
		WorkspaceOwner: r.workspaceProjectOwner(req),
		ActorID:        ownerID, ProjectID: req.Ref.ProjectID,
		RootID: req.Ref.RootID, RootInstance: req.Ref.RootInstance, Revision: req.Ref.Revision,
		RootPath: strings.TrimSpace(req.RootPath), Capability: capability,
		ExpiresAt:         mandate.ExpiresAt.UTC(),
		MandateGeneration: mandate.Generation, DecisionVersion: currentVersion,
	}, nil
}

func (r *projectDialogReadGrantSource) checkTrustedFacts(ctx context.Context,
	req kanban.ProjectDialogReadGrantRequest) error {
	if r == nil || r.kanban == nil {
		return projectDialogGrantDenied("kanban service unavailable")
	}
	if r.projects == nil {
		return projectDialogGrantDenied("project map unavailable")
	}
	if r.owners == nil {
		return projectDialogGrantDenied("project owner index unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req.ContextKey != kanban.ProjectMainContextKey || strings.TrimSpace(req.TaskID) != "" {
		return projectDialogGrantDenied("read grant only covers project main context")
	}
	if strings.TrimSpace(req.RootPath) == "" {
		return projectDialogGrantDenied("project root path unavailable")
	}
	if err := r.projects.VerifyRef(req.Ref); err != nil {
		return projectDialogGrantDenied("project ref is not the current active mapping: %v", err)
	}
	if r.localNodeID == "" {
		return projectDialogGrantDenied("local node identity unavailable")
	}
	if strings.TrimSpace(req.Ref.NodeID) != r.localNodeID {
		return projectDialogGrantDenied("project ref node %q is not local node %q", req.Ref.NodeID, r.localNodeID)
	}
	if strings.HasPrefix(req.Ref.RootInstance, pilotRootPrefix) {
		// 任务库可能还缓存着旧根。每次授权解析都按当前目录登记核验。
		ws, ok := r.kanban.Roots.(*api.AppContext)
		if !ok || ws == nil || ws.Dirs == nil {
			return projectDialogGrantDenied("local project registry unavailable")
		}
		current, found := ws.Dirs.Get(req.RootID)
		if !found || current.RootPath != req.RootPath || !pilotRootMatches(r.localNodeID, current, req.Ref) {
			return projectDialogGrantDenied("project root registration changed")
		}
	}
	if req.ProjectID != req.Ref.ProjectID || req.RootID != req.Ref.RootID {
		return projectDialogGrantDenied("context project/root does not match project ref")
	}
	return nil
}

func (r *projectDialogReadGrantSource) resolveMandate(ctx context.Context,
	req kanban.ProjectDialogReadGrantRequest) (controlsync.ProjectMandate, string, int64, error) {
	binding, ok, err := r.owners.Owner(req.ProjectID)
	if err != nil {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project owner lookup failed: %v", err)
	}
	if !ok || strings.TrimSpace(binding.OwnerID) == "" ||
		binding.NodeID != req.Ref.NodeID || binding.RootID != req.Ref.RootID ||
		binding.RootInstance != req.Ref.RootInstance || binding.Revision != req.Ref.Revision {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project owner binding is missing or stale")
	}
	ownerID := strings.TrimSpace(binding.OwnerID)
	if ownerID != strings.TrimSpace(req.OwnerID) {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project context owner %q does not match owner binding %q", req.OwnerID, ownerID)
	}
	store, err := r.kanban.TaskStoreForRoot(req.RootID)
	if err != nil {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("local task store unavailable: %v", err)
	}
	local := kanban.NewProjectOwnership(store, req.Ref.NodeID, r.link)
	if !local.PrimaryAvailable() && !r.nodeWorkspaceRead(req.Ref) {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project primary is unavailable")
	}
	owner, found, err := local.ProjectOwner(ctx, req.ProjectID)
	if err != nil {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("local project owner lookup failed: %v", err)
	}
	if !found || owner.OwnerID != ownerID || owner.NodeID != req.Ref.NodeID ||
		owner.RootID != req.Ref.RootID || owner.RootInstance != req.Ref.RootInstance ||
		owner.Revision != req.Ref.Revision {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("local project owner is missing or does not match binding")
	}
	currentVersion, err := local.ProjectDecisionVersion(ctx, req.ProjectID)
	if err != nil {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project decision version unavailable: %v", err)
	}
	if owner.DecisionVersion != currentVersion {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("local project owner decision version is stale")
	}
	role := string(actionclass.RoleRouter)
	mandate, ok, err := r.owners.WorkMandate(req.ProjectID, ownerID, role, "", "")
	if err != nil {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate lookup failed: %v", err)
	}
	if !ok {
		if r.workspaceProjectOwner(req) {
			// Owner authority derives from the verified binding, not a stored lease.
			return controlsync.ProjectMandate{}, ownerID, currentVersion, nil
		}
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate missing for actor %q role %q", ownerID, role)
	}
	if mandate.ProjectID != req.ProjectID || mandate.ActorID != ownerID ||
		mandate.Role != role || mandate.TaskID != "" || mandate.SessionKey != "" ||
		mandate.Generation <= 0 {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate is malformed")
	}
	if mandate.Revoked {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate revoked")
	}
	ownerAccess := r.workspaceProjectOwner(req)
	now := r.clockNow()
	if !ownerAccess && !mandate.ExpiresAt.IsZero() && !now.Before(mandate.ExpiresAt.UTC()) {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate expired")
	}
	if !ownerAccess && mandate.DecisionVersion != currentVersion && !local.OnlyApprovedTaskActions(ctx, req.Ref, ownerID, "", mandate.DecisionVersion, currentVersion) {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate decision version %d is stale (current %d)",
				mandate.DecisionVersion, currentVersion)
	}
	if !mandateHasScope(mandate.Scopes, actionclass.ScopeRead) {
		return controlsync.ProjectMandate{}, "", 0,
			projectDialogGrantDenied("project read mandate lacks %q scope", actionclass.ScopeRead)
	}
	if ownerAccess {
		mandate.ExpiresAt = time.Time{}
	}
	return mandate, ownerID, currentVersion, nil
}

func (r *projectDialogReadGrantSource) resolveCapability(ctx context.Context,
	req kanban.ProjectDialogReadGrantRequest) (kanban.RouterReadCapability, error) {
	adapter := strings.TrimSpace(req.Adapter)
	if adapter == "" {
		return kanban.RouterReadCapability{}, projectDialogCapabilityDenied("router adapter unavailable")
	}
	capability, err := r.capability.resolve(ctx, req)
	if err != nil {
		return kanban.RouterReadCapability{}, projectDialogCapabilityDenied(
			"verified capability for adapter %q unavailable: %v", adapter, err)
	}
	if strings.TrimSpace(capability.Adapter) != adapter {
		return kanban.RouterReadCapability{}, projectDialogCapabilityDenied(
			"capability adapter %q does not match router adapter %q", capability.Adapter, adapter)
	}
	if !capability.Verified || capability.VerifiedAt.IsZero() ||
		!capability.ToolPolicyEnforced || !capability.WorkingDirectoryIsolated ||
		!capability.BuiltinToolsDisabled || !capability.ExternalToolsDisabled {
		return kanban.RouterReadCapability{}, projectDialogCapabilityDenied(
			"adapter %q capability is not verified with all read isolation requirements", adapter)
	}
	return capability, nil
}

func (r *projectDialogReadGrantSource) clockNow() time.Time {
	if r != nil && r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}

func projectDialogGrantDenied(format string, args ...any) error {
	return fmt.Errorf("%w: project dialog read grant denied: %s",
		kanban.ErrRouterReadUnauthorized, fmt.Sprintf(format, args...))
}

func projectDialogCapabilityDenied(format string, args ...any) error {
	return fmt.Errorf("%w: project dialog read capability blocked: %s",
		kanban.ErrRouterReadCapabilityUnverified, fmt.Sprintf(format, args...))
}

// Node workspaces own only explicitly registered roots on the current device.
// Imported projects, remote refs and all lifecycle actions still require the
// control plane. Never turn an explicitly disconnected primary link into a grant.
func (r *projectDialogReadGrantSource) nodeWorkspaceRead(ref controlsync.ProjectRef) bool {
	if r.manager == nil || r.role.IsController() || r.manager.shared.projectPrimaryLink != nil || ref.NodeID != r.localNodeID || !strings.HasPrefix(ref.RootInstance, pilotRootPrefix) {
		return false
	}
	ws, ok := r.kanban.Roots.(*api.AppContext)
	return ok && r.workspaceOwner(ws)
}

func (r *projectDialogReadGrantSource) workspaceOwner(ws *api.AppContext) bool {
	m := r.manager
	if m == nil || m.Role() != r.role || ws == nil || ws.Kanban != r.kanban || ws.RuntimeUserID() == "" || ws.RuntimeUserID() != r.accountID || r.owners == nil || r.projects == nil {
		return false
	}
	node, _ := m.NodeIdentity()
	return node != "" && node == r.localNodeID
}

// workspaceProjectOwner is restricted to the current account's locally
// registered project-main. The caller still validates the authoritative ref,
// owner binding, generation, scope and revocation independently.
func (r *projectDialogReadGrantSource) workspaceProjectOwner(req kanban.ProjectDialogReadGrantRequest) bool {
	ws, ok := r.kanban.Roots.(*api.AppContext)
	return ok && r.workspaceOwner(ws) && req.ContextKey == kanban.ProjectMainContextKey && req.OwnerID == kanban.ProjectMainContextKey && strings.HasPrefix(req.Ref.RootInstance, pilotRootPrefix) && r.kanban.ApprovalUser() == ws.RuntimeUserID()
}

// ProjectOwnerAccess is consumed by task authorization after checking its
// durable registration and current task binding.
func (r *projectDialogReadGrantSource) ProjectOwnerAccess(ctx context.Context, main kanban.ProjectContext, actor string) bool {
	if r == nil || r.kanban == nil || r.kanban.Roots == nil || actor == "" || actor != r.kanban.ApprovalUser() {
		return false
	}
	root, err := r.kanban.Roots.GetRoot(main.RootID)
	if err != nil {
		return false
	}
	req := kanban.ProjectDialogReadGrantRequest{RootID: main.RootID, RootPath: root.RootPath, ProjectID: main.ProjectID, ContextKey: main.ContextKey, OwnerID: main.OwnerID, Ref: main.Ref}
	if !r.workspaceProjectOwner(req) || r.checkTrustedFacts(ctx, req) != nil {
		return false
	}
	_, _, _, err = r.resolveMandate(ctx, req)
	return err == nil
}
