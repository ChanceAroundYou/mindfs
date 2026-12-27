package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	projectref "mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
)

// G-WTQ P2 项目只读委托控制节点窄入口。给已映射且已有主对话的单项目签发或
// 撤销只读委托；主线随后接用户入口。本入口只执行显式操作：动作、期望代次、
// 过期时间（签发）与原始绑定缺一拒绝；不自动建映射或委托，不接受任意 scope
// （角色/作用域固定，见 controlsync.ProjectReadMandate*）。全部事实以
// workspaceManager 现有账号工作区、节点身份、项目映射、负责人索引与本地
// 归属/决定版本为依据。

// ErrProjectReadMandateDenied 是窄入口的事实核对拒绝；调用方按明确拒绝处理，
// 不得降级为默认授权。
var ErrProjectReadMandateDenied = errors.New("project read mandate denied")

// ProjectReadMandateAction 是窄入口允许的显式操作。
type ProjectReadMandateAction string

const (
	// ProjectReadMandateIssue 签发只读委托。
	ProjectReadMandateIssue ProjectReadMandateAction = "issue"
	// ProjectReadMandateRevoke 撤销只读委托。
	ProjectReadMandateRevoke ProjectReadMandateAction = "revoke"
)

// ProjectReadMandateInput 是一次显式签发/撤销请求；Ref 是签发时持有的原始
// 绑定，必须仍是当前活动映射。
type ProjectReadMandateInput struct {
	ownerBound         bool // Internal workspace owner only. Explicit delegates still need a deadline.
	Action             ProjectReadMandateAction
	Ref                projectref.ProjectRef
	ActorID            string
	ExpectedGeneration int64
	ExpiresAt          time.Time
}

// ProjectReadMandateResult 是操作后的委托与当时决定版本。
type ProjectReadMandateResult struct {
	Mandate         controlsync.ProjectMandate
	ActorID         string
	DecisionVersion int64
}

// ApplyProjectReadMandate 在主控节点上对单项目执行只读委托签发或撤销。
// ws 是目标账户已构建的工作区（主对话与决定版本取自该账户的任务库）。
func (m *workspaceManager) ApplyProjectReadMandate(ctx context.Context, ws *api.AppContext,
	in ProjectReadMandateInput) (ProjectReadMandateResult, error) {
	if m == nil || ws == nil || ws.Kanban == nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied("workspace or kanban service unavailable")
	}
	if !m.Role().IsController() {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"project read mandate entry is controller-only (role %q)", m.Role())
	}
	return m.applyBoundProjectRead(ctx, ws, in, m.shared.projectMap, m.shared.projectOwnerIndex)
}

// Verify against the same profile that owns the session and its project.
func (m *workspaceManager) applyBoundProjectRead(ctx context.Context, ws *api.AppContext, in ProjectReadMandateInput, projects *controlsync.ProjectMap, owners *controlsync.ProjectOwnerIndex) (ProjectReadMandateResult, error) {
	if projects == nil || owners == nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied("project map or owner index unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ref := in.Ref
	if err := validateProjectReadMandateRequest(in, ref); err != nil {
		return ProjectReadMandateResult{}, err
	}
	nodeID, _ := m.NodeIdentity()
	if strings.TrimSpace(nodeID) == "" {
		return ProjectReadMandateResult{}, projectReadMandateDenied("local node identity unavailable")
	}
	if ref.NodeID != strings.TrimSpace(nodeID) {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"project ref node %q is not local node %q", ref.NodeID, nodeID)
	}
	if err := projects.VerifyRef(ref); err != nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"project ref is not the current active mapping: %v", err)
	}
	binding, ok, err := owners.Owner(ref.ProjectID)
	if err != nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied("project owner lookup failed: %v", err)
	}
	if !ok || strings.TrimSpace(binding.OwnerID) == "" {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"authoritative owner binding missing for project %q", ref.ProjectID)
	}
	if binding.NodeID != ref.NodeID || binding.RootID != ref.RootID ||
		binding.RootInstance != ref.RootInstance || binding.Revision != ref.Revision {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"owner binding is stale relative to project ref")
	}
	actorID := strings.TrimSpace(in.ActorID)
	if actorID != strings.TrimSpace(binding.OwnerID) {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"actor %q does not match authoritative owner binding %q", actorID, binding.OwnerID)
	}
	store, err := ws.Kanban.TaskStoreForRoot(ref.RootID)
	if err != nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied("local task store unavailable: %v", err)
	}
	main, found, err := ws.Kanban.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID,
		kanban.ProjectMainContextKey)
	if err != nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied("project main context lookup failed: %v", err)
	}
	if !found {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"project %q has no main context on this node", ref.ProjectID)
	}
	if main.OwnerID != actorID || main.Ref != ref {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"project main context does not match binding or ref")
	}
	local := kanban.NewProjectOwnership(store, ref.NodeID, m.shared.projectPrimaryLink)
	decisionVersion, err := local.ProjectDecisionVersion(ctx, ref.ProjectID)
	if err != nil {
		return ProjectReadMandateResult{}, projectReadMandateDenied(
			"project decision version unavailable: %v", err)
	}

	var mandate controlsync.ProjectMandate
	switch in.Action {
	case ProjectReadMandateIssue:
		if in.ownerBound {
			mandate, err = owners.GrantWorkMandate(projects, ref, controlsync.ProjectMandate{ActorID: actorID, Role: controlsync.ProjectReadMandateRole, Generation: in.ExpectedGeneration, DecisionVersion: decisionVersion, Scopes: []string{controlsync.ProjectReadMandateScope}})
		} else {
			mandate, err = controlsync.IssueProjectReadMandate(owners,
				projects, ref, actorID, in.ExpectedGeneration, decisionVersion, in.ExpiresAt)
		}
	case ProjectReadMandateRevoke:
		mandate, err = controlsync.RevokeProjectReadMandate(owners,
			ref, actorID, in.ExpectedGeneration)
	}
	if err != nil {
		return ProjectReadMandateResult{},
			fmt.Errorf("%w: %w", ErrProjectReadMandateDenied, err)
	}
	return ProjectReadMandateResult{
		Mandate: mandate, ActorID: actorID, DecisionVersion: decisionVersion,
	}, nil
}

func validateProjectReadMandateRequest(in ProjectReadMandateInput, ref projectref.ProjectRef) error {
	switch in.Action {
	case ProjectReadMandateIssue, ProjectReadMandateRevoke:
	default:
		return projectReadMandateDenied("explicit action %q required (issue|revoke)", in.Action)
	}
	if strings.TrimSpace(ref.ProjectID) == "" || strings.TrimSpace(ref.NodeID) == "" ||
		strings.TrimSpace(ref.RootID) == "" || strings.TrimSpace(ref.RootInstance) == "" ||
		ref.Revision < 1 {
		return projectReadMandateDenied("original project binding is incomplete: %+v", ref)
	}
	if strings.TrimSpace(in.ActorID) == "" {
		return projectReadMandateDenied("actor id required")
	}
	if in.ExpectedGeneration <= 0 {
		return projectReadMandateDenied("expected generation must be positive")
	}
	if in.Action == ProjectReadMandateIssue && !in.ownerBound {
		expiresAt := in.ExpiresAt.UTC()
		if expiresAt.IsZero() || !expiresAt.After(time.Now().UTC()) {
			return projectReadMandateDenied("issue requires a future expires_at")
		}
	}
	return nil
}

func projectReadMandateDenied(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProjectReadMandateDenied, fmt.Sprintf(format, args...))
}
