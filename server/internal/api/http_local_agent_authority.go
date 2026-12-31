package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

// ProjectRefResolver 由服务端把目标节点与根解析为 1a 项目引用。
type ProjectRefResolver interface {
	ResolveProjectRef(nodeID, rootID string) (controlsync.ProjectRef, error)
}

const (
	approvalHeaderName        = "X-MindFS-Approval-ID"
	decisionVersionHeaderName = "X-MindFS-Decision-Version"
	actionIDHeaderName        = "X-MindFS-Action-ID"
)

func withAuthorityPrecondition(base map[string]any, d actionclass.Decision) map[string]any {
	out := make(map[string]any, len(base)+2)
	for k, v := range base {
		out[k] = v
	}
	if _, ok := out["decision_version"]; !ok {
		out["decision_version"] = d.DecisionVersion
	}
	if _, ok := out["mandate_generation"]; !ok {
		out["mandate_generation"] = d.MandateGeneration
	}
	return out
}

func parseDecisionVersion(r *http.Request) int64 {
	raw := firstNonEmpty(r.URL.Query().Get("decision_version"), r.Header.Get(decisionVersionHeaderName))
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

func parseApprovalID(r *http.Request) string {
	return firstNonEmpty(r.Header.Get(approvalHeaderName), r.URL.Query().Get("approval_id"))
}

func (h *HTTPHandler) localAgentActionRequest(r *http.Request, in agentgw.PolicyInput) (actionclass.Request, int64) {
	source := actionclass.SourceManagedToken
	if _, ok := sessionCaller(r); ok {
		source = actionclass.SourceSessionChannel
	}
	switch in.Caller.Role {
	case agentgw.RoleOperator:
		source = actionclass.SourceOperatorAuth
	case agentgw.RoleLocalCLI:
		if _, ok := sessionCaller(r); !ok {
			source = actionclass.SourceLoopbackCLI
		}
	}
	targetNode := firstNonEmpty(in.TargetNode, in.Caller.NodeName)
	targetRoot := firstNonEmpty(in.TargetRootID, in.Caller.RootID)
	var ref controlsync.ProjectRef
	// Ordinary chat delivery resolves both project instances in the caller's
	// profile at send time. The lifecycle registry can belong to another profile.
	chatSend := source == actionclass.SourceSessionChannel && in.Caller.Role == agentgw.RoleChat &&
		in.Action == agentgw.ActionSessionSend && h.OutgoingSessionLink != nil
	if !chatSend && h.ProjectRefs != nil && targetRoot != "" {
		if resolved, err := h.ProjectRefs.ResolveProjectRef(firstNonEmpty(targetNode, h.NodeName), targetRoot); err == nil {
			ref = resolved
		}
	}
	actor := actionclass.ManagedActor{
		UserID: in.Caller.UserID, Role: actionclass.ActorRole(in.Caller.Role),
		NodeID: in.Caller.NodeName, RootID: in.Caller.RootID,
		SessionKey: in.Caller.SessionKey, TaskID: in.Caller.TaskID,
		RunflowID: in.Caller.RunflowID, RunflowNodeID: in.Caller.RunflowNodeID,
		Source: source, Resolved: true,
	}
	report, _ := r.Context().Value(localWorkerMessageKey{}).(bool)
	requestedVersion := parseDecisionVersion(r)
	if requestedVersion < 0 {
		requestedVersion = 0
	}
	return actionclass.Request{
		Actor:        actor,
		WorkerReport: report,
		Action:       actionclass.Action(in.Action),
		Target: actionclass.Target{
			ProjectRef: ref,
			NodeID:     targetNode,
			RootID:     targetRoot,
			TaskID:     firstNonEmpty(in.TargetTaskID, in.Caller.TaskID),
			SessionKey: firstNonEmpty(in.TargetSessionKey, in.Caller.SessionKey),
			ActionID:   firstNonEmpty(r.URL.Query().Get("action_id"), r.Header.Get(actionIDHeaderName)),
			State:      actionclass.TargetActive,
			Running:    in.TargetRunning,
		},
		DecisionVersion: requestedVersion,
	}, requestedVersion
}

func (h *HTTPHandler) denyLocalAgent(code actionclass.Code, msg string) (actionclass.Decision, agentgw.PolicyDecision, bool) {
	denied := actionclass.Decision{Allowed: false, Code: code, Message: msg}
	return denied, agentgw.PolicyDecision{
		Decision: agentgw.DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
		Code: string(code), Message: msg,
	}, false
}

func mapAuthorityDenied(d actionclass.Decision) (actionclass.Decision, agentgw.PolicyDecision, bool) {
	switch d.Code {
	case actionclass.CodeAllow, actionclass.CodeApprovalRequired, actionclass.CodeOperatorRequired:
		return d, agentgw.PolicyDecision{}, true
	}
	return d, agentgw.PolicyDecision{
		Decision: agentgw.DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
		Code: string(d.Code), Message: d.Message,
	}, false
}

func (h *HTTPHandler) authorizeLocalAgent(r *http.Request, in agentgw.PolicyInput, params map[string]any) (actionclass.Decision, agentgw.PolicyDecision, bool) {
	req, _ := h.localAgentActionRequest(r, in)
	req.Parameters = params
	approvalID := parseApprovalID(r)
	if approvalID == "" {
		d := h.LocalAgentAuthority.Authorize(r.Context(), req)
		return mapAuthorityDenied(d)
	}
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		return h.denyLocalAgent(actionclass.CodeApprovalInvalid, "approval store not available")
	}
	first := h.LocalAgentAuthority.Authorize(r.Context(), req)
	if first.Allowed || first.Code != actionclass.CodeApprovalRequired {
		if first.Allowed {
			return h.denyLocalAgent(actionclass.CodeApprovalInvalid, "approval supplied for an action that does not require one")
		}
		return mapAuthorityDenied(first)
	}
	ask, err := lifecycle.GetTaskApproval(r.Context(), approvalID)
	if err != nil {
		return h.denyLocalAgent(actionclass.CodeApprovalInvalid, "approval not found")
	}
	if code, msg := matchApprovalAsk(ask, req); code != "" {
		return h.denyLocalAgent(code, msg)
	}
	if code, msg := approvalAskStatus(ask, h.LocalAgentAuthority.Now); code != "" {
		return h.denyLocalAgent(code, msg)
	}
	binding, code, msg := buildApprovalBinding(ask, req, first)
	if code != "" {
		return h.denyLocalAgent(code, msg)
	}
	req.Approval = binding
	if req.DecisionVersion == 0 {
		req.DecisionVersion = first.DecisionVersion
	}
	second := h.LocalAgentAuthority.Authorize(r.Context(), req)
	if !second.Allowed {
		return mapAuthorityDenied(second)
	}
	// CAS approved -> executing 是防重放的最终闸门：并发/重复请求只有一个能继续。
	if _, err := lifecycle.ClaimTaskApprovalExecution(r.Context(), approvalID, req.Actor.UserID, "local_agent_gateway", ""); err != nil {
		if errors.Is(err, mindfs.ErrPendingAskAlreadyClaimed) || errors.Is(err, mindfs.ErrPendingAskExecutionUnknown) ||
			errors.Is(err, mindfs.ErrPendingAskNotOpen) {
			return h.denyLocalAgent(actionclass.CodeApprovalReplayed, "approval already consumed")
		}
		return h.denyLocalAgent(actionclass.CodeApprovalInvalid, "approval claim failed: "+err.Error())
	}
	return second, agentgw.PolicyDecision{}, true
}

func matchApprovalAsk(ask mindfs.PendingAsk, req actionclass.Request) (actionclass.Code, string) {
	if ask.ActionKind != string(req.Action) {
		return actionclass.CodeApprovalActionMismatch, "approval bound to another action"
	}
	if ask.UserID != "" && ask.UserID != req.Actor.UserID {
		return actionclass.CodeApprovalSubjectMismatch, "approval bound to another subject"
	}
	targetNode := firstNonEmpty(req.Target.NodeID, req.Actor.NodeID)
	if node, _ := ask.ActionTarget["node_id"].(string); node != "" && node != targetNode {
		return actionclass.CodeApprovalTargetMismatch, "approval bound to another target node"
	}
	if ask.RootID != "" && ask.RootID != req.Target.RootID {
		return actionclass.CodeApprovalTargetMismatch, "approval bound to another target root"
	}
	if root, _ := ask.ActionTarget["root_id"].(string); root != "" && root != req.Target.RootID {
		return actionclass.CodeApprovalTargetMismatch, "approval bound to another target root"
	}
	if taskID, _ := ask.ActionTarget["task_id"].(string); taskID != "" && req.Target.TaskID != "" && taskID != req.Target.TaskID {
		return actionclass.CodeApprovalTargetMismatch, "approval bound to another target task"
	}
	wantDigest, err := actionclass.ParamsDigest(req.Parameters)
	if err != nil {
		return actionclass.CodeApprovalInvalid, "cannot digest request parameters"
	}
	storedDigest, err := actionclass.ParamsDigest(ask.ActionPayload)
	if err != nil || storedDigest != wantDigest {
		return actionclass.CodeApprovalParamsMismatch, "approval bound to different parameters"
	}
	return "", ""
}

func approvalAskStatus(ask mindfs.PendingAsk, now func() time.Time) (actionclass.Code, string) {
	switch ask.Status {
	case mindfs.PendingAskStatusApproved:
	case mindfs.PendingAskStatusPending:
		return actionclass.CodeApprovalInvalid, "approval has not been decided"
	case mindfs.PendingAskStatusExpired:
		return actionclass.CodeApprovalExpired, "approval expired"
	case mindfs.PendingAskStatusExecuting, mindfs.PendingAskStatusExecutionUnknown,
		mindfs.PendingAskStatusExecuted, mindfs.PendingAskStatusFailed:
		return actionclass.CodeApprovalReplayed, "approval already consumed"
	default:
		return actionclass.CodeApprovalInvalid, "approval is not usable in status " + string(ask.Status)
	}
	nowTime := time.Now().UTC()
	if now != nil {
		nowTime = now()
	}
	if ask.ExpiresAt != nil && !nowTime.Before(*ask.ExpiresAt) {
		return actionclass.CodeApprovalExpired, "approval expired"
	}
	if strings.TrimSpace(string(ask.DecidedBy)) == "" || ask.DecidedAt == nil {
		return actionclass.CodeApprovalInvalid, "approval has no user decision"
	}
	return "", ""
}

func buildApprovalBinding(ask mindfs.PendingAsk, req actionclass.Request, first actionclass.Decision) (*actionclass.ApprovalBinding, actionclass.Code, string) {
	digest, err := actionclass.ParamsDigest(req.Parameters)
	if err != nil {
		return nil, actionclass.CodeApprovalInvalid, "cannot digest request parameters"
	}
	if code, msg := approvalVersionCheck(ask, first); code != "" {
		return nil, code, msg
	}
	version := first.DecisionVersion
	if req.DecisionVersion != 0 && req.DecisionVersion != version {
		return nil, actionclass.CodeApprovalVersionMismatch, "approval bound to another decision version"
	}
	binding := &actionclass.ApprovalBinding{
		ApprovalID: ask.ID, ActorKey: req.Actor.Key(), SubjectUserID: req.Actor.UserID,
		TargetNode: firstNonEmpty(req.Target.NodeID, req.Actor.NodeID),
		ProjectID:  req.Target.ProjectRef.ProjectID, RootID: req.Target.ProjectRef.RootID,
		RootInstance: req.Target.ProjectRef.RootInstance, Action: req.Action,
		ParamsDigest: digest, DecisionVersion: version, MandateGeneration: first.MandateGeneration,
		ApprovedBy: string(ask.DecidedBy), ApprovedAt: derefTime(ask.DecidedAt), ExpiresAt: derefTime(ask.ExpiresAt),
	}
	return binding, "", ""
}

func approvalVersionCheck(ask mindfs.PendingAsk, first actionclass.Decision) (actionclass.Code, string) {
	if raw, ok := ask.ActionPrecondition["decision_version"]; ok {
		if v := anyInt64(raw); v != first.DecisionVersion {
			return actionclass.CodeApprovalVersionMismatch, "approval bound to another decision version"
		}
	}
	if raw, ok := ask.ActionPrecondition["mandate_generation"]; ok {
		if v := anyInt64(raw); v != first.MandateGeneration {
			return actionclass.CodeApprovalVersionMismatch, "approval bound to another mandate generation"
		}
	}
	return "", ""
}

func anyInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case string:
		parsed, _ := strconv.ParseInt(n, 10, 64)
		return parsed
	default:
		return 0
	}
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// ApprovalConsumed 实现 actionclass.ApprovalVerifier：离开 approved 的审批均视为已消费。
func (h *HTTPHandler) ApprovalConsumed(ctx context.Context, approvalID string) (bool, error) {
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		return false, errors.New("approval store not available")
	}
	ask, err := lifecycle.GetTaskApproval(ctx, approvalID)
	if err != nil {
		return false, err
	}
	switch ask.Status {
	case mindfs.PendingAskStatusPending, mindfs.PendingAskStatusApproved:
		return false, nil
	default:
		return true, nil
	}
}
