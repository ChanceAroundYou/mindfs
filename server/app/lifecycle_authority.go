package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

// lifecycleAuthorityResolver 把 1c Authorizer 接到真实 1a ProjectMap、1b 本地
// 归属存储与负责人索引上的有效委托/停止记录。任何依赖缺失都返回拒绝错误，
// 绝不放行。
type lifecycleAuthorityResolver struct {
	projects      *controlsync.ProjectMap
	owners        *controlsync.ProjectOwnerIndex
	mindfs        *mindfs.Service
	link          mindfs.ProjectPrimaryLink
	controllerID  string
	localNodeID   string
	localNodeName string
	sessionLinks  *sessionLinkPolicy
}

func newLifecycleAuthorityResolver(
	projects *controlsync.ProjectMap,
	owners *controlsync.ProjectOwnerIndex,
	svc *mindfs.Service,
	link mindfs.ProjectPrimaryLink,
) *lifecycleAuthorityResolver {
	return &lifecycleAuthorityResolver{projects: projects, owners: owners, mindfs: svc, link: link}
}

// ResolveProjectRef 由服务端按目标节点与根解析项目引用；不信任客户端自报。
func (r *lifecycleAuthorityResolver) ResolveProjectRef(nodeID, rootID string) (controlsync.ProjectRef, error) {
	if r == nil || r.projects == nil {
		return controlsync.ProjectRef{}, controlsync.ErrProjectNotFound
	}
	nodeID = strings.TrimSpace(nodeID)
	if r.localNodeID != "" && nodeID == r.localNodeName {
		nodeID = r.localNodeID
	}
	ref, ok, err := r.projects.Resolve(nodeID, strings.TrimSpace(rootID))
	if err != nil {
		return controlsync.ProjectRef{}, err
	}
	if !ok {
		return controlsync.ProjectRef{}, fmt.Errorf("%w: %s/%s", controlsync.ErrProjectNotFound, nodeID, rootID)
	}
	return ref, nil
}

func (r *lifecycleAuthorityResolver) localOwnership(ref controlsync.ProjectRef, actor actionclass.ManagedActor) (*mindfs.ProjectOwnership, error) {
	if r == nil || r.owners == nil || r.mindfs == nil {
		return nil, actionclass.ErrOwnershipUnavailable
	}
	if strings.TrimSpace(ref.ProjectID) == "" || strings.TrimSpace(ref.RootID) == "" {
		return nil, actionclass.ErrMandateMissing
	}
	// 远端根不必在主控注册为本地目录。由已解析的本地身份进入主控设备库，
	// 再按目标的完整项目引用查询决定和停止记录。
	root := ref.RootID
	if r.controllerID != "" && ref.NodeID != r.controllerID {
		root = actor.RootID
	}
	store, err := r.mindfs.TaskStoreForRoot(root)
	if err != nil {
		return nil, fmt.Errorf("%w: task store unavailable", actionclass.ErrOwnershipUnavailable)
	}
	return mindfs.NewProjectOwnership(store, ref.NodeID, r.link), nil
}

// ResolveMandate 返回控制端委托与 1b 本地归属核对后的有效委托。
func (r *lifecycleAuthorityResolver) ResolveMandate(ctx context.Context, q actionclass.MandateQuery) (actionclass.Mandate, error) {
	ref := q.Target.ProjectRef
	own, err := r.localOwnership(ref, q.Actor)
	if err != nil {
		return actionclass.Mandate{}, err
	}
	// 断线/离线时不能取得新许可：主控链路不可达即拒绝。
	if !own.PrimaryAvailable() {
		return actionclass.Mandate{}, actionclass.ErrOwnershipUnavailable
	}
	binding, ok, err := r.owners.Owner(ref.ProjectID)
	if err != nil {
		return actionclass.Mandate{}, fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if !ok || binding.OwnerID == "" || binding.NodeID != ref.NodeID || binding.RootID != ref.RootID ||
		binding.RootInstance != ref.RootInstance || binding.Revision != ref.Revision {
		return actionclass.Mandate{}, actionclass.ErrMandateMissing
	}
	owner, found, err := own.ProjectOwner(ctx, ref.ProjectID)
	if err != nil {
		return actionclass.Mandate{}, fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if !found || owner.OwnerID != binding.OwnerID || owner.NodeID != ref.NodeID ||
		owner.RootID != ref.RootID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
		return actionclass.Mandate{}, actionclass.ErrMandateMissing
	}
	currentVersion, err := own.ProjectDecisionVersion(ctx, ref.ProjectID)
	if err != nil {
		return actionclass.Mandate{}, fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if owner.DecisionVersion != currentVersion {
		return actionclass.Mandate{}, actionclass.ErrMandateStale
	}
	record, found, err := r.owners.WorkMandate(ref.ProjectID, q.Actor.UserID, string(q.Actor.Role), q.Actor.TaskID, q.Actor.SessionKey)
	if err != nil {
		return actionclass.Mandate{}, fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if !found {
		return actionclass.Mandate{}, actionclass.ErrMandateMissing
	}
	if record.DecisionVersion != currentVersion {
		return actionclass.Mandate{}, actionclass.ErrMandateStale
	}
	return actionclass.Mandate{
		ActorID: record.ActorID, ProjectID: record.ProjectID, Role: actionclass.ActorRole(record.Role),
		TaskID: record.TaskID, Generation: record.Generation, DecisionVersion: record.DecisionVersion,
		Scopes: append([]string(nil), record.Scopes...), ExpiresAt: record.ExpiresAt, Revoked: record.Revoked,
	}, nil
}

// ActiveProhibitions 把 1b 已确认停止映射为项目禁令；未确认停止不误停。
func (r *lifecycleAuthorityResolver) ActiveProhibitions(ctx context.Context, q actionclass.MandateQuery) ([]actionclass.Prohibition, error) {
	ref := q.Target.ProjectRef
	own, err := r.localOwnership(ref, q.Actor)
	if err != nil {
		return nil, err
	}
	stops, err := own.ListProjectStops(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	out := make([]actionclass.Prohibition, 0, len(stops))
	for _, stop := range stops {
		if !stop.Confirmed {
			continue
		}
		out = append(out, actionclass.Prohibition{
			ProjectID: stop.ProjectID, ActionID: stop.ActionID, Active: true,
			Reason: "confirmed project stop", StopReceipt: stop.RequestID,
		})
	}
	return out, nil
}

// RecheckTarget 在目标端实际执行前再次核对项目引用、归属/决定版本、有效委托
// 与已确认停止。它与 Authorizer 的放行判断分开保留，供本地/转发执行前闸门调用。
func (r *lifecycleAuthorityResolver) RecheckTarget(ctx context.Context, req actionclass.Request) error {
	return r.recheckTarget(ctx, req, false)
}

// recheckRouterPeer is only wired to the in-process active-turn bridge.
func (r *lifecycleAuthorityResolver) recheckRouterPeer(ctx context.Context, req actionclass.Request) error {
	if !peerWorkspaceCommand(req.Action) || req.Actor.Role != actionclass.RoleRouter || req.Actor.Source != actionclass.SourceManagedToken || !req.Actor.Resolved || req.Actor.UserID == "" || r.controllerID == "" || req.Actor.NodeID == "" || req.Target.NodeID == req.Actor.NodeID || req.Target.NodeID != req.Target.ProjectRef.NodeID || req.Target.RootID != req.Target.ProjectRef.RootID || req.Actor.TaskID != "" || req.Target.TaskID != "" {
		return actionclass.ErrMandateMissing
	}
	return r.recheckTarget(ctx, req, true)
}

// WriteProjectSessionReviewForTurn verifies the live main turn and exact ordinary
// target. Recheck current ownership and stops at the delivery boundary.
func (r *lifecycleAuthorityResolver) recheckProjectSessionReview(ctx context.Context, req actionclass.Request) error {
	if r == nil || strings.TrimSpace(req.Target.ProjectRef.ProjectID) == "" ||
		strings.TrimSpace(req.Actor.SessionKey) == "" || strings.TrimSpace(req.Actor.SessionKey) != req.Actor.SessionKey ||
		strings.TrimSpace(req.Target.SessionKey) != req.Target.SessionKey ||
		req.Action != actionclass.ActionSessionSend || req.Actor.Role != actionclass.RoleRouter ||
		req.Actor.Source != actionclass.SourceManagedToken || !req.Actor.Resolved || req.Actor.UserID == "" ||
		r.controllerID == "" || req.Actor.NodeID != r.controllerID || req.Target.NodeID != r.controllerID ||
		req.Target.NodeID != req.Target.ProjectRef.NodeID || req.Target.RootID != req.Target.ProjectRef.RootID ||
		req.Actor.RootID == "" || req.Target.State != actionclass.TargetActive ||
		req.Target.SessionKey == "" || req.Actor.TaskID != "" || req.Target.TaskID != "" {
		return actionclass.ErrMandateMissing
	}
	return r.recheckTargetScope(ctx, req, false, "session.send:"+req.Target.SessionKey)
}

func (r *lifecycleAuthorityResolver) recheckTarget(ctx context.Context, req actionclass.Request, verifiedRouterTurn bool) error {
	return r.recheckTargetScope(ctx, req, verifiedRouterTurn, "")
}

func (r *lifecycleAuthorityResolver) recheckTargetScope(ctx context.Context, req actionclass.Request, verifiedRouterTurn bool, exactScope string) error {
	ref := req.Target.ProjectRef
	if exactScope == "" && r != nil && r.sessionLinks.allowed(ctx, req) {
		return nil
	}
	if api.IsLocalTaskGateway(ctx) && localTaskAction(req.Action) && (r == nil || !r.localTaskChatOpen(ctx, req.Actor)) {
		return actionclass.ErrMandateMissing
	}
	if strings.TrimSpace(ref.ProjectID) == "" {
		// 未映射根没有项目委托可兜底。入队前再核验，避免已归档或
		// 已停用的会话沿用首次判定。
		if req.Action == actionclass.ActionSessionSend && req.Actor.Role == actionclass.RoleChat &&
			(req.Actor.RootID != req.Target.RootID || req.Actor.SessionKey != req.Target.SessionKey || req.Actor.NodeID != req.Target.NodeID) {
			return actionclass.ErrMandateMissing
		}
		return nil
	}
	if r == nil || r.projects == nil || r.owners == nil || r.mindfs == nil {
		return actionclass.ErrOwnershipUnavailable
	}
	if err := r.projects.VerifyRef(ref); err != nil {
		return fmt.Errorf("%w: %v", actionclass.ErrMandateStale, err)
	}
	// The primary checks the target index. The receiver checks its own owner and stops.
	// A verified router callback additionally rechecks the originating live turn.
	if verifiedRouterTurn || peerWorkspaceCommand(req.Action) && req.Actor.Role == actionclass.RoleOperator && req.Actor.Source == actionclass.SourceOperatorAuth && req.Actor.Resolved && req.Actor.UserID != "" && r.controllerID != "" && req.Actor.NodeID == r.controllerID && ref.NodeID != r.controllerID && req.Target.NodeID == ref.NodeID && req.Target.RootID == ref.RootID && req.Actor.TaskID == "" && req.Target.TaskID == "" {
		binding, ok, err := r.owners.Owner(ref.ProjectID)
		if err != nil {
			return actionclass.ErrOwnershipUnavailable
		}
		if !ok || binding.OwnerID == "" || binding.NodeID != ref.NodeID || binding.RootID != ref.RootID || binding.RootInstance != ref.RootInstance || binding.Revision != ref.Revision {
			return actionclass.ErrMandateMissing
		}
		return nil
	}
	own, err := r.localOwnership(ref, req.Actor)
	if err != nil {
		return err
	}
	if !own.PrimaryAvailable() {
		// A missing primary configuration on a local edge/worker does not
		// invalidate its own registered workspace. An explicitly configured
		// disconnected link still fails closed.
		_, implicitUnavailable := r.link.(unavailableProjectPrimary)
		if !implicitUnavailable || !(localTaskCommand(ctx, req) || req.LocalWorkerReport()) {
			return actionclass.ErrOwnershipUnavailable
		}
	}
	binding, ok, err := r.owners.Owner(ref.ProjectID)
	if err != nil {
		return fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if !ok || binding.OwnerID == "" || binding.NodeID != ref.NodeID || binding.RootID != ref.RootID ||
		binding.RootInstance != ref.RootInstance || binding.Revision != ref.Revision {
		return actionclass.ErrMandateMissing
	}
	owner, found, err := own.ProjectOwner(ctx, ref.ProjectID)
	if err != nil {
		return fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if !found || owner.OwnerID != binding.OwnerID || owner.NodeID != ref.NodeID ||
		owner.RootID != ref.RootID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
		return actionclass.ErrMandateMissing
	}
	currentVersion, err := own.ProjectDecisionVersion(ctx, ref.ProjectID)
	if err != nil {
		return fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	if owner.DecisionVersion != currentVersion {
		return actionclass.ErrMandateStale
	}
	if localWorkspaceCommand(req) {
		return recheckProjectStops(ctx, own, req)
	}
	record, found, err := r.owners.WorkMandate(ref.ProjectID, req.Actor.UserID, string(req.Actor.Role), req.Actor.TaskID, req.Actor.SessionKey)
	if err != nil {
		return fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	// Only the dedicated review bridge supplies the exact target scope.
	localReview := req.Action == actionclass.ActionSessionSend && req.Actor.Role == actionclass.RoleRouter &&
		exactScope == "session.send:"+req.Target.SessionKey && req.Actor.RootID == ref.RootID
	if localReview {
		main, ok, err := r.mindfs.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, mindfs.ProjectMainContextKey)
		if err != nil {
			return actionclass.ErrOwnershipUnavailable
		}
		if !ok || main.Ref != ref || main.OwnerID != owner.OwnerID || main.SessionKey != req.Actor.SessionKey ||
			req.Target.SessionKey == main.SessionKey || r.mindfs.ApprovalUser() != req.Actor.UserID {
			return actionclass.ErrMandateMissing
		}
	}
	// The local workspace grants these operations directly. Only an explicit
	// revocation of an old ticket still applies, regardless of expiry or scope.
	if localTaskCommand(ctx, req) || localReview || req.LocalWorkerReport() {
		if found && record.Revoked {
			return actionclass.ErrMandateStale
		}
		return recheckProjectStops(ctx, own, req)
	}
	if !found {
		return actionclass.ErrMandateMissing
	}
	if record.Revoked || record.Generation <= 0 ||
		(!record.ExpiresAt.IsZero() && !time.Now().UTC().Before(record.ExpiresAt)) ||
		record.DecisionVersion != currentVersion {
		return actionclass.ErrMandateStale
	}
	if (req.Action == actionclass.ActionProjectRouterSelect || req.Action == actionclass.ActionProjectRouterCreate) && req.Actor.NodeID != ref.NodeID && (!mandateHasScope(record.Scopes, actionclass.ScopeManage) || !mandateHasScope(record.Scopes, actionclass.ScopeCrossNode)) {
		return actionclass.ErrMandateMissing
	}
	if exactScope != "" && !mandateHasScope(record.Scopes, exactScope) {
		return actionclass.ErrMandateMissing
	}
	if scope := actionclass.SessionSendScope(req); scope != "" &&
		!mandateHasScope(record.Scopes, scope) && !mandateHasScope(record.Scopes, actionclass.ScopeManage) {
		return actionclass.ErrMandateMissing
	}
	return recheckProjectStops(ctx, own, req)
}

func localTaskCommand(ctx context.Context, req actionclass.Request) bool {
	if !api.IsLocalTaskGateway(ctx) {
		return false
	}
	if !localTaskAction(req.Action) {
		return false
	}
	a, t := req.Actor, req.Target
	return a.Resolved && a.Role == actionclass.RoleChat &&
		(a.Source == actionclass.SourceManagedToken || a.Source == actionclass.SourceSessionChannel) &&
		a.UserID != "" && a.NodeID != "" && a.NodeID == t.NodeID &&
		(t.ProjectRef.ProjectID == "" || (api.LocalTaskNodeID(ctx) == t.ProjectRef.NodeID && t.RootID == t.ProjectRef.RootID)) && a.RootID != "" && a.RootID == t.RootID &&
		a.SessionKey != "" && a.SessionKey == t.SessionKey && a.TaskID == ""
}

func localTaskAction(action actionclass.Action) bool {
	return action == actionclass.ActionRead || action == actionclass.ActionTaskCreate || action == actionclass.ActionTaskStart
}

func (r *lifecycleAuthorityResolver) localTaskChatOpen(ctx context.Context, a actionclass.ManagedActor) bool {
	if r.sessionLinks == nil || r.sessionLinks.app == nil {
		return false
	}
	mgr, err := r.sessionLinks.app.GetSessionManager(a.RootID)
	if err != nil {
		return false
	}
	meta, err := mgr.GetMeta(ctx, a.SessionKey)
	return err == nil && meta != nil && meta.Key == a.SessionKey && meta.Type == session.TypeChat &&
		meta.TaskID == "" && meta.ParentSessionKey == "" && meta.ArchivedAt == nil && meta.ClosedAt == nil
}

func localWorkspaceCommand(req actionclass.Request) bool {
	switch req.Action {
	case actionclass.ActionProjectRouterStatus, actionclass.ActionProjectRouterSelect, actionclass.ActionProjectRouterCreate:
	case actionclass.ActionProjectRouterRenewRead, actionclass.ActionProjectRouterRenewTask, actionclass.ActionProjectRouterTakeover:
		if req.Actor.Role != actionclass.RoleOperator {
			return false
		}
	default:
		return false
	}
	a, t := req.Actor, req.Target
	if a.UserID == "" || a.NodeID == "" || a.NodeID != t.NodeID || t.ProjectRef.NodeID != t.NodeID || t.RootID == "" || t.RootID != t.ProjectRef.RootID || a.TaskID != "" || t.TaskID != "" || !a.Resolved {
		return false
	}
	if a.Role == actionclass.RoleOperator {
		return a.Source == actionclass.SourceOperatorAuth
	}
	return a.Role == actionclass.RoleChat && a.RootID == t.RootID && a.SessionKey != "" && a.SessionKey == t.SessionKey
}

func recheckProjectStops(ctx context.Context, own *mindfs.ProjectOwnership, req actionclass.Request) error {
	stops, err := own.ListProjectStops(ctx, req.Target.ProjectRef)
	if err != nil {
		return fmt.Errorf("%w: %v", actionclass.ErrOwnershipUnavailable, err)
	}
	for _, stop := range stops {
		if !stop.Confirmed {
			continue
		}
		if stop.ActionID == "" || (req.Target.ActionID != "" && stop.ActionID == req.Target.ActionID) {
			return fmt.Errorf("%w: %s", actionclass.ErrProhibited, stop.ActionID)
		}
	}
	return nil
}

// recheckPeerStatus verifies the target node's current binding and stop state.
// The primary has already authenticated the originating actor and issued the
// one-use receipt; this check never manufactures a local actor identity.
func (r *lifecycleAuthorityResolver) recheckPeerStatus(ctx context.Context, ref controlsync.ProjectRef) error {
	if r == nil || r.projects == nil || r.owners == nil || r.mindfs == nil {
		return actionclass.ErrOwnershipUnavailable
	}
	if err := r.projects.VerifyRef(ref); err != nil {
		return err
	}
	store, err := r.mindfs.TaskStoreForRoot(ref.RootID)
	if err != nil {
		return actionclass.ErrOwnershipUnavailable
	}
	own := mindfs.NewProjectOwnership(store, ref.NodeID, r.link)
	// The caller has just consumed a one-use receipt from the configured primary.
	binding, ok, err := r.owners.Owner(ref.ProjectID)
	if err != nil || !ok || binding.OwnerID == "" || binding.NodeID != ref.NodeID || binding.RootID != ref.RootID || binding.RootInstance != ref.RootInstance || binding.Revision != ref.Revision {
		return actionclass.ErrMandateMissing
	}
	owner, ok, err := own.ProjectOwner(ctx, ref.ProjectID)
	if err != nil || !ok || owner.OwnerID != binding.OwnerID || owner.NodeID != ref.NodeID || owner.RootID != ref.RootID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
		return actionclass.ErrMandateMissing
	}
	return recheckProjectStops(ctx, own, actionclass.Request{Action: actionclass.ActionProjectRouterStatus, Target: actionclass.Target{ProjectRef: ref}})
}

type unavailableProjectPrimary struct{}

func (unavailableProjectPrimary) ProjectLinkAvailable() bool { return false }

func (unavailableProjectPrimary) DeliverProjectForward(context.Context, mindfs.ProjectForwardEnvelope) (mindfs.ProjectReceipt, error) {
	return mindfs.ProjectReceipt{}, mindfs.ErrProjectPrimaryUnavailable
}

func wireLifecycleAuthority(handler *api.HTTPHandler, shared sharedServices, svc *mindfs.Service) {
	link := shared.projectPrimaryLink
	// 只有主控能在没有远程链路时直接使用本地授权事实。
	if link == nil && !handler.NodeRole.IsController() {
		link = unavailableProjectPrimary{}
	}
	projects, owners := shared.projectMap, shared.projectOwnerIndex
	if handler.AppContext != nil && handler.AppContext.ChatProjects != nil && handler.AppContext.ChatProjectOwners != nil {
		projects, owners = handler.AppContext.ChatProjects, handler.AppContext.ChatProjectOwners
	}
	resolver := newLifecycleAuthorityResolver(projects, owners, svc, link)
	resolver.localNodeID, resolver.localNodeName = handler.NodeID, handler.NodeName
	if handler.NodeRole.IsController() {
		resolver.controllerID = handler.NodeID
		handler.LifecyclePrimaryCheck = resolver.checkPrimaryGrant
	}
	var verifier actionclass.ProjectVerifier
	if projects != nil {
		verifier = projects
	}
	authority := actionclass.NewAuthorizer(verifier, resolver)
	if handler.LocalAgentAuthority == nil && handler.AppContext != nil && shared.projectMap != nil {
		projects := handler.AppContext.ChatProjects
		if projects == nil {
			projects = shared.projectMap
		}
		resolver.sessionLinks = &sessionLinkPolicy{app: handler.AppContext,
			nodeID: handler.NodeID, nodeName: handler.NodeName, projects: projects, instanceID: shared.relayInstanceID}
		handler.AcceptSessionLink = resolver.sessionLinks.accept
		handler.OutgoingSessionLink = resolver.sessionLinks.outgoing
		handler.ChatProjectRead = resolver.chatProjectRead
		handler.ChatProjectMessage = resolver.chatProjectMessage
		handler.ChatNotRevoked = resolver.chatNotRevoked
		authority.LocalSessionGrant = resolver.sessionLinks.allowed
	}
	if handler.LocalAgentAuthority == nil {
		handler.LocalAgentAuthority = authority
	}
	if handler.ProjectRefs == nil {
		handler.ProjectRefs = resolver
	}
	if handler.ProjectRouterPeerRecheck == nil && handler.NodeRole.IsController() {
		handler.ProjectRouterPeerRecheck = resolver.recheckRouterPeer
	}
	if handler.ProjectSessionReviewRecheck == nil && handler.NodeRole.IsController() {
		handler.ProjectSessionReviewRecheck = resolver.recheckProjectSessionReview
	}
	if handler.ProjectPeerStatusRecheck == nil {
		handler.ProjectPeerStatusRecheck = resolver.recheckPeerStatus
	}
	if handler.TargetExecutionRecheck == nil {
		handler.TargetExecutionRecheck = resolver.RecheckTarget
	}
	if handler.NodeRole.IsController() && svc != nil && shared.projectMap != nil && shared.projectOwnerIndex != nil {
		svc.SetProjectSessionReviewWriter(handler.WriteProjectSessionReviewForTurn)
		svc.SetProjectReviewPeerDelivery(handler.ReadProjectReviewPeerDelivery)
	}
	if svc != nil && shared.projectMap != nil && shared.projectOwnerIndex != nil {
		svc.SetProjectPeerStatusReader(handler.ReadProjectPeerForTurn)
		svc.SetWorkerResourceResolver(resolver.workerResourceResolver(handler))
		svc.SetProjectPeerWriter(handler.WriteProjectPeerForTurn)
	}
	wireLifecycleTargetGate(handler, shared, svc, link)
}

// checkPrimaryGrant 在目标实际消费前重新读取主控事实，原请求由主控保留。
func (r *lifecycleAuthorityResolver) checkPrimaryGrant(ctx context.Context, req actionclass.Request, want actionclass.GrantRequest, owner string) error {
	if err := r.RecheckTarget(ctx, req); err != nil {
		return err
	}
	binding, ok, err := r.owners.Owner(want.ProjectID)
	if err != nil || !ok || owner == "" || binding.OwnerID != owner {
		return actionclass.ErrGrantRecheck
	}
	m, err := r.ResolveMandate(ctx, actionclass.MandateQuery{Actor: req.Actor, Target: req.Target, Action: req.Action})
	if err != nil || m.Revoked || m.Generation != want.MandateGeneration || m.DecisionVersion != want.DecisionVersion || (!m.ExpiresAt.IsZero() && !time.Now().Before(m.ExpiresAt)) {
		return actionclass.ErrGrantMandate
	}
	for _, scope := range want.Scopes {
		if !mandateHasScope(m.Scopes, scope) {
			return actionclass.ErrGrantMandate
		}
	}
	return nil
}

func peerWorkspaceCommand(a actionclass.Action) bool {
	return a == actionclass.ActionProjectRouterStatus || a == actionclass.ActionProjectRouterCreate || a == actionclass.ActionProjectRouterSelect || a == actionclass.ActionProjectRouterEditDocument
}
