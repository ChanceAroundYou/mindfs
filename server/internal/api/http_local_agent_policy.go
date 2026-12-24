package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// localAgentGovernanceMeta is the client-supplied confirmation pair accepted by
// every mutating gateway endpoint (`?confirm=1&reason=...` with JSON body
// fallback).
type localAgentGovernanceMeta struct {
	Confirm bool
	Reason  string
}

func parseLocalAgentGovernanceMeta(r *http.Request, body []byte) localAgentGovernanceMeta {
	q := r.URL.Query()
	meta := localAgentGovernanceMeta{
		Confirm: parseConfirmFlag(q.Get("confirm")),
		Reason:  strings.TrimSpace(q.Get("reason")),
	}
	if meta.Reason == "" || !meta.Confirm {
		var payload map[string]any
		if len(body) > 0 && json.Unmarshal(body, &payload) == nil {
			if v, ok := payload["confirm"].(bool); ok && v {
				meta.Confirm = true
			}
			if v, ok := payload["reason"].(string); ok && strings.TrimSpace(v) != "" {
				meta.Reason = strings.TrimSpace(v)
			}
		}
	}
	return meta
}

func parseConfirmFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}

// enforceLocalAgentPolicy is the single gateway choke point. It returns
// (decision, true) when the call may proceed. Otherwise it has already written
// the structured governance response and returns false.
func (h *HTTPHandler) enforceLocalAgentPolicy(
	w http.ResponseWriter,
	r *http.Request,
	in agentgw.PolicyInput,
	approvalSummary string,
	approvalPayload map[string]any,
) (agentgw.PolicyDecision, bool) {
	return h.enforceLocalAgentPolicyWithPrecondition(w, r, in, approvalSummary, approvalPayload, nil)
}

func (h *HTTPHandler) enforceLocalAgentPolicyWithPrecondition(
	w http.ResponseWriter,
	r *http.Request,
	in agentgw.PolicyInput,
	approvalSummary string,
	approvalPayload map[string]any,
	approvalPrecondition map[string]any,
) (agentgw.PolicyDecision, bool) {
	// Only a direct, tokenless CLI request to this node may skip the
	// operator gate, and only when the 1c authority is not wired. Once wired,
	// identity-less callers must be rejected by the authorizer.
	if h.LocalAgentAuthority == nil && h.directLocalCLI(r, in.Caller, in.TargetNode) {
		return agentgw.PolicyDecision{Decision: agentgw.DecisionAllow}, true
	}
	// 1c：所有入口先走服务端共用授权校验（受管身份、动作分类、项目关联、
	// 1b 委托/禁令、R02 审批绑定）。审批与操作员身份分支交给下方 policy
	// 生成既有结构化响应；其余拒绝在此 fail-closed。
	var authorityBinding actionclass.Decision
	if h.LocalAgentAuthority != nil {
		authDecision, denied, ok := h.authorizeLocalAgent(r, in, approvalPayload)
		if !ok {
			writeGovernanceResponse(w, http.StatusForbidden, denied, map[string]any{
				"error":         denied.Message,
				"action_status": "fail_closed",
				"code":          denied.Code,
				"action_kind":   string(in.Action),
				"message":       denied.Message,
			})
			return denied, false
		}
		authorityBinding = authDecision
		if authDecision.Code == actionclass.CodeApprovalRequired || authDecision.Code == actionclass.CodeOperatorRequired {
			approvalPrecondition = withAuthorityPrecondition(approvalPrecondition, authDecision)
		}
	}
	decision := agentgw.EvaluatePolicy(in)
	switch decision.Decision {
	case agentgw.DecisionAllow:
		if h.TargetExecutionRecheck != nil {
			req, _ := h.localAgentActionRequest(r, in)
			req.Parameters = approvalPayload
			if err := h.TargetExecutionRecheck(r.Context(), req); err != nil {
				denied := targetRecheckDecision(err)
				writeGovernanceResponse(w, http.StatusForbidden, denied, map[string]any{
					"error":         denied.Message,
					"action_status": "fail_closed",
					"code":          denied.Code,
					"action_kind":   string(in.Action),
					"message":       denied.Message,
				})
				return denied, false
			}
		}
		if authorityBinding.Code == actionclass.CodeAllow {
			decision.MandateGeneration = authorityBinding.MandateGeneration
			decision.DecisionVersion = authorityBinding.DecisionVersion
			decision.Scopes = append([]string(nil), authorityBinding.Scopes...)
		}
		h.writeWorkerAuditIfNeeded(r.Context(), in, decision)
		return decision, true
	case agentgw.DecisionWarnConfirm:
		writeGovernanceResponse(w, http.StatusConflict, decision, map[string]any{
			"error":         decision.Message,
			"action_status": "warn_confirm",
			"code":          decision.Code,
			"action_kind":   string(in.Action),
			"message":       decision.Message,
		})
		return decision, false
	case agentgw.DecisionEscalateRouter:
		writeGovernanceResponse(w, http.StatusConflict, decision, map[string]any{
			"error":         decision.Message,
			"action_status": "escalated",
			"code":          decision.Code,
			"action_kind":   string(in.Action),
			"message":       decision.Message,
		})
		return decision, false
	case agentgw.DecisionRequireApproval:
		h.writeApprovalRequired(w, r, in, decision, approvalSummary, approvalPayload, approvalPrecondition)
		return decision, false
	default: // DecisionFailClosed
		writeGovernanceResponse(w, http.StatusForbidden, decision, map[string]any{
			"error":         decision.Message,
			"action_status": "fail_closed",
			"code":          decision.Code,
			"action_kind":   string(in.Action),
			"message":       decision.Message,
		})
		return decision, false
	}
}

func (h *HTTPHandler) writeApprovalRequired(
	w http.ResponseWriter,
	r *http.Request,
	in agentgw.PolicyInput,
	decision agentgw.PolicyDecision,
	summary string,
	payload map[string]any,
	precondition map[string]any,
) {
	if h.ApprovalCreator == nil {
		body := map[string]any{
			"error":         "approval_store_not_ready",
			"action_status": "fail_closed",
			"code":          "approval_store_not_ready",
			"action_kind":   string(in.Action),
			"message":       "L3 approval store is not wired on this node; action denied",
		}
		writeGovernanceResponse(w, http.StatusNotImplemented, agentgw.PolicyDecision{
			Decision: agentgw.DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
			Code: "approval_store_not_ready",
		}, body)
		return
	}
	taskID := firstNonEmpty(in.TargetTaskID, in.Caller.TaskID)
	approvalID, err := h.ApprovalCreator.CreateTaskApproval(r.Context(), kanban.TaskApprovalRequest{
		UserID:        in.Caller.UserID,
		OriginNode:    in.Caller.NodeName,
		OriginRootID:  firstNonEmpty(in.TargetRootID, in.Caller.RootID),
		OriginTaskID:  firstNonEmpty(in.TargetTaskID, in.Caller.TaskID),
		OriginSession: firstNonEmpty(in.TargetSessionKey, in.Caller.SessionKey),
		CallerRole:    string(in.Caller.Role),
		CallerAgent:   in.Caller.Agent,
		TargetNode:    firstNonEmpty(in.TargetNode, in.Caller.NodeName, h.NodeName),
		TargetRootID:  firstNonEmpty(in.TargetRootID, in.Caller.RootID),
		ActionKind:    string(in.Action),
		Summary:       summary,
		Reason:        in.Reason,
		Payload:       payload,
		Precondition:  precondition,
	})
	if err != nil {
		status, code := approvalCreateFailure(err)
		writeGovernanceResponse(w, status, decision, map[string]any{
			"error":         err.Error(),
			"action_status": "fail_closed",
			"code":          code,
			"action_kind":   string(in.Action),
		})
		return
	}
	body := map[string]any{
		"action_status": "pending_approval",
		"approval_id":   approvalID,
		"action_kind":   string(in.Action),
		"summary":       summary,
		"message":       "action requires user approval",
	}
	if taskID != "" {
		body["task_id"] = taskID
	}
	writeGovernanceResponse(w, http.StatusAccepted, decision, body)
}

// approvalCreateFailure maps approval creation failures to HTTP status/code.
// Decision-id reuse conflicts and stale preconditions are client-visible 409.
func approvalCreateFailure(err error) (int, string) {
	switch {
	case errors.Is(err, agentgw.ErrApprovalDecisionConflict):
		return http.StatusConflict, "approval_decision_conflict"
	case errors.Is(err, agentgw.ErrPreconditionFailed):
		return http.StatusConflict, "precondition_failed"
	default:
		return http.StatusInternalServerError, "approval_create_failed"
	}
}

func (h *HTTPHandler) writeWorkerAuditIfNeeded(ctx context.Context, in agentgw.PolicyInput, decision agentgw.PolicyDecision) {
	if !decision.AuditRequired || in.Caller.Role != agentgw.RoleWorker {
		return
	}
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || strings.TrimSpace(in.Caller.TaskID) == "" {
		return
	}
	_ = h.AppContext.Kanban.AppendWorkerAuditEvent(
		ctx, firstNonEmpty(in.TargetRootID, in.Caller.RootID), in.Caller.TaskID,
		in.Caller.SessionKey, string(in.Action), in.Reason,
	)
}

func targetRecheckDecision(err error) agentgw.PolicyDecision {
	code := actionclass.CodeOwnershipUnavailable
	switch {
	case errors.Is(err, actionclass.ErrProhibited), errors.Is(err, actionclass.ErrGrantProhibited):
		code = actionclass.CodeProhibited
	case errors.Is(err, actionclass.ErrMandateStale), errors.Is(err, actionclass.ErrGrantStaleVersion):
		code = actionclass.CodeMandateStale
	case errors.Is(err, actionclass.ErrMandateMissing), errors.Is(err, actionclass.ErrGrantMandate):
		code = actionclass.CodeMandateMissing
	}
	return agentgw.PolicyDecision{
		Decision: agentgw.DecisionFailClosed, ActionStatus: "fail_closed", ExitCode: 13,
		Code: string(code), Message: err.Error(),
	}
}

func writeGovernanceResponse(w http.ResponseWriter, status int, decision agentgw.PolicyDecision, body map[string]any) {
	body["exit_code"] = decision.ExitCode
	if decision.ActionStatus != "" {
		body["action_status"] = decision.ActionStatus
	} else if v, ok := body["action_status"]; !ok || v == "" {
		body["action_status"] = string(decision.Decision)
	}
	writeJSONStatus(w, status, body)
}

func writeJSONStatus(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func atoiOr(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

func (h *HTTPHandler) directLocalCLI(r *http.Request, id agentgw.CallerIdentity, target string) bool {
	return id.Role == agentgw.RoleLocalCLI && len(r.Header.Values(callerTokenHeaderName)) == 0 && localAgentIsLocalTarget(h, target)
}
