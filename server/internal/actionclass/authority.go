package actionclass

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/controlsync"
)

// Authorizer 是 1c 服务端共用授权校验。所有入口应至少完成：
//  1. 从受管身份解析 ManagedActor（不信任客户端角色或提示）
//  2. 用同一动作分类（action.go）
//  3. 核对项目关联/修订（controlsync.VerifyRef）——映射不是许可
//  4. 经 1b 窄接口取有效委托与禁令（缺权即拒绝）
//  5. 绑定并核对用户审批（主体/目标/动作/参数/版本，重放拒绝）
type Authorizer struct {
	// LocalSessionGrant 核实普通会话发信的账户、会话状态及项目实例。
	LocalSessionGrant func(context.Context, Request) bool
	Projects          ProjectVerifier
	Ownership         OwnershipResolver
	Approvals         ApprovalVerifier
	Now               func() time.Time
}

func NewAuthorizer(projects ProjectVerifier, ownership OwnershipResolver) *Authorizer {
	if ownership == nil {
		ownership = UnavailableOwnership{}
	}
	return &Authorizer{Projects: projects, Ownership: ownership, Now: func() time.Time { return time.Now().UTC() }}
}

func (a *Authorizer) now() time.Time {
	if a != nil && a.Now != nil {
		return a.Now()
	}
	return time.Now().UTC()
}

func deny(code Code, class ActionClass, msg string, blockers ...string) Decision {
	return Decision{
		Allowed: false, Code: code, Layer: class.Layer, Blockers: blockers,
		Message: msg, Consequence: append([]R02Boundary(nil), class.R02...),
	}
}

// Authorize 执行共享授权判定。返回 Decision.Allowed=false 时调用方不得执行。
func (a *Authorizer) Authorize(ctx context.Context, req Request) Decision {
	class, ok := Classify(req.Action, ClassifyFlags{
		TargetRunning: req.Target.Running,
		CrossNode:     crossNode(req.Actor, req.Target),
	})
	if !ok {
		return deny(CodeUnknownAction, ActionClass{}, fmt.Sprintf("unknown action %q", req.Action))
	}
	if !req.Actor.Resolved || !trustedSource(req.Actor.Source) || strings.TrimSpace(req.Actor.UserID) == "" {
		return deny(CodeActorUnresolved, class, "actor must be resolved by the server from a managed identity")
	}
	if mismatchedClaim(req.Actor, req.Claimed) {
		return deny(CodeOriginMismatch, class, "client-claimed role or origin does not match managed identity")
	}

	// 项目引用只证明项目身份与修订，不是许可。
	if err := a.verifyProjectRef(req.Target.ProjectRef, class.ProjectScoped); err != nil {
		return deny(err.code, class, err.msg)
	}
	if class.ProjectScoped && req.Target.ProjectRef.ProjectID == "" {
		return deny(CodeProjectRefRequired, class, "project-scoped action requires a verified project reference")
	}

	if req.Target.State == TargetUnknown && !class.ReadOnly {
		return deny(CodeIllegalState, class, "target state is unknown; authorized action cannot run")
	}

	operator := req.Actor.Role == RoleOperator
	if !operator {
		if code, msg := a.checkActorScope(req, class); code != "" {
			return deny(code, class, msg)
		}
	}

	// 终态管理（R03）：总结/改名/归档/取消归档允许；恢复执行必须显式继续。
	if req.Target.State == TargetTerminal {
		if class.Execution || req.Action == ActionTaskReopen {
			if !req.ExplicitContinue {
				return deny(CodeTerminalRequiresExplicit, class, "terminal task only resumes on explicit continue")
			}
			if !operator {
				if code, msg := a.checkMandate(ctx, req, class, &Mandate{}); code != "" {
					return deny(code, class, msg)
				}
			}
		} else if !class.TerminalManage && !class.ReadOnly && req.Action != ActionTaskMessage {
			return deny(CodeIllegalState, class, "terminal task only allows summarize, rename, archive, unarchive or explicit continue")
		}
	}

	var mandate Mandate
	var requiredScopes []string
	if !operator {
		need, scopes := needsMandate(req, class)
		requiredScopes = scopes
		if need && req.Action == ActionSessionSend && req.Actor.Role == RoleChat &&
			req.Actor.Source == SourceSessionChannel &&
			len(scopes) == 1 &&
			(scopes[0] == ScopeManage || scopes[0] == ScopeCrossNode) &&
			a.LocalSessionGrant != nil && a.LocalSessionGrant(ctx, req) {
			requiredScopes = []string{"session.send:" + req.Target.SessionKey}
		} else if need {
			code, msg, resolved := a.resolveMandate(ctx, req, scopes)
			if code != "" {
				return deny(code, class, msg)
			}
			mandate = resolved
		}
	}

	decisionVersion := req.DecisionVersion
	if decisionVersion == 0 {
		decisionVersion = mandate.DecisionVersion
	}
	if mandate.DecisionVersion != 0 && decisionVersion != 0 && decisionVersion != mandate.DecisionVersion {
		return deny(CodeMandateStale, class, "decision version is stale")
	}

	decision := Decision{
		Allowed: true, Code: CodeAllow, Layer: class.Layer,
		MandateGeneration: mandate.Generation, DecisionVersion: decisionVersion,
		Scopes:      append([]string(nil), requiredScopes...),
		Consequence: append([]R02Boundary(nil), class.R02...),
	}
	if req.Actor.Role == RoleWorker && !class.ReadOnly {
		decision.AuditRequired = true
	}
	if class.Audit {
		decision.AuditRequired = true
	}

	// R02 七类边界与 L3：非操作员必须带用户审批；内部授权消息不能替代。
	if class.NeedsUserApproval(req.Actor.Role) {
		switch req.Actor.Role {
		case RoleChat, RoleRouter, RoleWorker:
			if req.Approval == nil {
				decision.Allowed = false
				decision.Code = CodeApprovalRequired
				decision.NeedsApproval = true
				decision.ApprovalKind = string(req.Action)
				decision.Blockers = append(decision.Blockers, "approval_required")
				decision.Next = "request_user_approval"
				decision.Message = "R02 or high-risk action requires explicit user approval"
				if req.InternalAuthorization {
					decision.Blockers = append(decision.Blockers, "internal_authorization_not_sufficient")
				}
				return decision
			}
			if err := VerifyApproval(ctx, req, class, mandate, a.now(), a.Approvals); err != nil {
				code := CodeApprovalInvalid
				var ae *ApprovalError
				if errors.As(err, &ae) {
					code = ae.Code
				}
				return deny(code, class, err.Error(), string(code))
			}
		default:
			decision.Allowed = false
			decision.Code = CodeOperatorRequired
			decision.Blockers = append(decision.Blockers, "operator_identity_required")
			decision.Next = "use_authenticated_operator"
			decision.Message = "L3/R02 actions require an authenticated operator or approval-capable agent"
			return decision
		}
	}
	return decision
}

type refError struct {
	code Code
	msg  string
}

func (a *Authorizer) verifyProjectRef(ref controlsync.ProjectRef, required bool) *refError {
	present := strings.TrimSpace(ref.ProjectID) != "" || strings.TrimSpace(ref.RootID) != "" ||
		strings.TrimSpace(ref.NodeID) != "" || ref.Revision != 0 || strings.TrimSpace(ref.RootInstance) != ""
	if !present {
		if required {
			return &refError{CodeProjectRefRequired, "project-scoped action requires a verified project reference"}
		}
		return nil
	}
	if a == nil || a.Projects == nil {
		return &refError{CodeProjectVerifierUnavailable, "project verifier is not wired; fail closed"}
	}
	if err := a.Projects.VerifyRef(ref); err != nil {
		switch {
		case errors.Is(err, controlsync.ErrProjectRefStale):
			return &refError{CodeProjectRefStale, "project reference is stale: " + err.Error()}
		case errors.Is(err, controlsync.ErrProjectRefMismatch):
			return &refError{CodeProjectRefMismatch, "project reference does not match active mapping: " + err.Error()}
		default:
			return &refError{CodeProjectRefInvalid, "project reference invalid: " + err.Error()}
		}
	}
	return nil
}

func (a *Authorizer) checkActorScope(req Request, class ActionClass) (Code, string) {
	actor, target := req.Actor, req.Target
	ref := target.ProjectRef
	targetRoot := firstNonEmpty(target.RootID, ref.RootID)

	switch actor.Role {
	case RoleWorker:
		if actor.TaskID != "" && target.TaskID != "" && actor.TaskID != target.TaskID && !req.LocalWorkerReport() {
			return CodeScopeViolation, "worker cannot act outside its delegated task"
		}
		if actor.RootID != "" && targetRoot != "" && actor.RootID != targetRoot &&
			!(crossNode(actor, target) && target.ProjectRef.ProjectID != "") {
			return CodeScopeViolation, "worker cannot act outside its project root"
		}
	case RoleChat:
		if actor.RootID != "" && targetRoot != "" && actor.RootID != targetRoot &&
			req.Action != ActionTaskTakeover && !crossNode(actor, target) {
			// 允许后续由有效委托跨根/跨节点接管；没有委托会被 needsMandate 拦下。
			if !a.willCheckMandate(req, class) {
				return CodeScopeViolation, "chat session target is outside its root and has no mandate path"
			}
		}
	case RoleRouter:
		// Router 的项目范围访问全部要求有效委托。
	case RoleLocalCLI, RoleSchedule:
		if actor.RootID != "" && targetRoot != "" && actor.RootID != targetRoot {
			return CodeScopeViolation, "headless/schedule caller cannot cross project root"
		}
	default:
		if actor.RootID != "" && targetRoot != "" && actor.RootID != targetRoot {
			return CodeScopeViolation, "caller role cannot cross project root"
		}
	}
	if class.ReadOnly && actor.RootID != "" && targetRoot != "" && actor.RootID != targetRoot && !a.willCheckMandate(req, class) {
		return CodeScopeViolation, "read target is outside caller scope"
	}
	return "", ""
}

func (a *Authorizer) willCheckMandate(req Request, _ ActionClass) bool {
	if req.Actor.Role == RoleOperator {
		return false
	}
	if req.Actor.Role == RoleRouter {
		return true
	}
	if req.Action == ActionTaskTakeover {
		return true
	}
	if crossNode(req.Actor, req.Target) {
		return true
	}
	if req.Actor.Role == RoleChat && req.Target.RootID != "" && req.Actor.RootID != "" && req.Target.RootID != req.Actor.RootID {
		return true
	}
	return false
}

// SessionSendScope 只用于同节点普通会话间的单向投递。委托本身已绑定项目、
// 账户、角色和来源会话，接收会话另作精确匹配。跨节点仍按原授权路径核验。
func SessionSendScope(req Request) string {
	if req.Action != ActionSessionSend || req.Actor.Role != RoleChat || req.Actor.TaskID != "" ||
		req.Actor.SessionKey == "" || req.Target.SessionKey == "" || req.Target.TaskID != "" ||
		req.Actor.NodeID == "" || req.Target.NodeID != req.Actor.NodeID ||
		req.Target.ProjectRef.ProjectID == "" || req.Target.ProjectRef.RootID != req.Target.RootID {
		return ""
	}
	return "session.send:" + req.Target.SessionKey
}

func needsMandate(req Request, class ActionClass) (bool, []string) {
	actor := req.Actor
	var scopes []string
	need := false
	if class.ReadOnly {
		scopes = append(scopes, ScopeRead)
	}
	if req.Action == ActionTaskTakeover {
		need = true
		scopes = append(scopes, ScopeTakeover)
	}
	if class.ProjectScoped {
		need = true
		scopes = append(scopes, ScopeProject)
	}
	if crossNode(actor, req.Target) {
		need = true
		scopes = append(scopes, ScopeCrossNode)
		// Permission to cross a node boundary does not authorize project changes.
		if req.Action == ActionProjectRouterCreate || req.Action == ActionProjectRouterSelect || req.Action == ActionProjectRouterEditDocument {
			scopes = append(scopes, ScopeManage)
		}
	}
	if class.TerminalManage {
		scopes = append(scopes, ScopeTerminal)
	}
	if actor.Role == RoleRouter {
		need = true
		if class.ReadOnly {
			if !has(scopes, ScopeRead) {
				scopes = append(scopes, ScopeRead)
			}
		} else {
			scopes = append(scopes, ScopeManage)
		}
	}
	if actor.Role == RoleChat && req.Target.RootID != "" && actor.RootID != "" && req.Target.RootID != actor.RootID {
		need = true
	}
	if actor.Role == RoleChat && (req.Target.SessionKey != "" && actor.SessionKey != "" && req.Target.SessionKey != actor.SessionKey) {
		need = true
	}
	if need && len(scopes) == 0 {
		if class.ReadOnly {
			scopes = append(scopes, ScopeRead)
		} else {
			scopes = append(scopes, ScopeManage)
		}
	}
	return need, dedupe(scopes)
}

func (a *Authorizer) checkMandate(ctx context.Context, req Request, class ActionClass, out *Mandate) (Code, string) {
	scopes := []string{ScopeManage}
	if req.Action == ActionTaskReopen || class.Execution {
		scopes = append(scopes, ScopeManage)
	}
	code, msg, m := a.resolveMandate(ctx, req, scopes)
	if code != "" {
		return code, msg
	}
	*out = m
	return "", ""
}

func (a *Authorizer) resolveMandate(ctx context.Context, req Request, scopes []string) (Code, string, Mandate) {
	resolver := OwnershipResolver(UnavailableOwnership{})
	if a != nil && a.Ownership != nil {
		resolver = a.Ownership
	}
	q := MandateQuery{Actor: req.Actor, Target: req.Target, Action: req.Action, Now: a.now()}
	m, err := resolver.ResolveMandate(ctx, q)
	if err != nil {
		code, msg := mapMandateErr(err)
		return code, msg, Mandate{}
	}
	if m.Revoked || m.Generation <= 0 || (!m.ExpiresAt.IsZero() && !a.now().Before(m.ExpiresAt)) {
		return CodeMandateStale, "effective mandate is revoked, expired or has no generation", Mandate{}
	}
	if m.ActorID != "" && m.ActorID != req.Actor.UserID {
		return CodeMandateMissing, "mandate belongs to another actor", Mandate{}
	}
	if m.ProjectID == "" || (req.Target.ProjectRef.ProjectID != "" && m.ProjectID != req.Target.ProjectRef.ProjectID) {
		return CodeMandateMissing, "mandate does not cover the target project", Mandate{}
	}
	if m.Role != "" && m.Role != req.Actor.Role {
		return CodeMandateMissing, "mandate role does not match resolved actor role", Mandate{}
	}
	// 保留原有管理委托；只有本次发送可改用收件会话专属范围。
	if scope := SessionSendScope(req); scope != "" && len(scopes) == 1 && scopes[0] == ScopeManage && !m.HasScope(ScopeManage) && m.HasScope(scope) {
		scopes[0] = scope
	}
	for _, scope := range scopes {
		if !m.HasScope(scope) {
			return CodeScopeViolation, fmt.Sprintf("mandate lacks scope %q", scope), Mandate{}
		}
	}
	prohibitions, err := resolver.ActiveProhibitions(ctx, q)
	if err != nil {
		code, msg := mapMandateErr(err)
		return code, msg, Mandate{}
	}
	for _, p := range prohibitions {
		if !p.Active || (p.ProjectID != "" && p.ProjectID != req.Target.ProjectRef.ProjectID) {
			continue
		}
		if p.Action != "" && p.Action != req.Action {
			continue
		}
		if p.ActionID != "" && p.ActionID != req.Target.ActionID {
			continue
		}
		if p.TaskID != "" && req.Target.TaskID != "" && p.TaskID != req.Target.TaskID {
			continue
		}
		if p.Generation > 0 && m.Generation < p.Generation {
			continue
		}
		msg := "action is prohibited by active stop"
		if p.Reason != "" {
			msg += ": " + p.Reason
		}
		return CodeProhibited, msg, Mandate{}
	}
	return "", "", m
}

func mapMandateErr(err error) (Code, string) {
	switch {
	case errors.Is(err, ErrOwnershipUnavailable):
		return CodeOwnershipUnavailable, "effective ownership authority unavailable (1b integration pending)"
	case errors.Is(err, ErrMandateMissing):
		return CodeMandateMissing, "no effective mandate for target"
	case errors.Is(err, ErrMandateStale):
		return CodeMandateStale, "mandate is stale or revoked"
	case errors.Is(err, ErrProhibited):
		return CodeProhibited, "action prohibited by active stop"
	default:
		return CodeOwnershipUnavailable, "ownership resolver failed: " + err.Error()
	}
}

func trustedSource(source SourceKind) bool {
	switch source {
	case SourceSessionChannel, SourceManagedToken, SourceOperatorAuth, SourceLoopbackCLI:
		return true
	default:
		return false
	}
}

func mismatchedClaim(actor ManagedActor, claimed *ClaimedSource) bool {
	if claimed == nil {
		return false
	}
	if v := strings.TrimSpace(claimed.Role); v != "" && v != string(actor.Role) {
		return true
	}
	if v := strings.TrimSpace(claimed.OriginNode); v != "" && v != actor.NodeID {
		return true
	}
	if v := strings.TrimSpace(claimed.OriginRootID); v != "" && v != actor.RootID {
		return true
	}
	if v := strings.TrimSpace(claimed.OriginSession); v != "" && v != actor.SessionKey {
		return true
	}
	if v := strings.TrimSpace(claimed.OriginTaskID); v != "" && v != actor.TaskID {
		return true
	}
	if v := strings.TrimSpace(claimed.DecisionSource); v != "" && v != "server" && v != "internal" {
		return true
	}
	return false
}

func crossNode(actor ManagedActor, target Target) bool {
	a, t := strings.TrimSpace(actor.NodeID), strings.TrimSpace(target.NodeID)
	return a != "" && t != "" && a != t
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if v := strings.TrimSpace(value); v != "" {
			return v
		}
	}
	return ""
}

func has(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func dedupe(values []string) []string {
	seen := map[string]bool{}
	out := values[:0]
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
