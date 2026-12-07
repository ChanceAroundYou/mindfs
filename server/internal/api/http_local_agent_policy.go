package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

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
	decision := agentgw.EvaluatePolicy(in)
	switch decision.Decision {
	case agentgw.DecisionAllow:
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
		h.writeApprovalRequired(w, r, in, decision, approvalSummary, approvalPayload)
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
	rootID := firstNonEmpty(in.TargetRootID, in.Caller.RootID)
	taskID := firstNonEmpty(in.TargetTaskID, in.Caller.TaskID)
	sessionKey := firstNonEmpty(in.TargetSessionKey, in.Caller.SessionKey)
	approvalID, err := h.ApprovalCreator.CreateTaskApproval(r.Context(), kanban.TaskApprovalRequest{
		RootID:        rootID,
		TaskID:        taskID,
		SessionKey:    sessionKey,
		OriginNode:    in.Caller.NodeName,
		OriginRootID:  in.Caller.RootID,
		OriginTaskID:  in.Caller.TaskID,
		OriginSession: in.Caller.SessionKey,
		CallerRole:    string(in.Caller.Role),
		CallerAgent:   in.Caller.Agent,
		TargetNode:    in.TargetNode,
		TargetRootID:  in.TargetRootID,
		ActionKind:    string(in.Action),
		Summary:       summary,
		Reason:        in.Reason,
		Payload:       payload,
	})
	if err != nil {
		writeGovernanceResponse(w, http.StatusInternalServerError, decision, map[string]any{
			"error":         err.Error(),
			"action_status": "fail_closed",
			"code":          "approval_create_failed",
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

func (h *HTTPHandler) writeWorkerAuditIfNeeded(ctx context.Context, in agentgw.PolicyInput, decision agentgw.PolicyDecision) {
	if !decision.AuditRequired || in.Caller.Role != agentgw.RoleWorker {
		return
	}
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || strings.TrimSpace(in.Caller.TaskID) == "" {
		return
	}
	_, _ = h.AppContext.Kanban.AppendWorkerAuditActivity(
		ctx, firstNonEmpty(in.TargetRootID, in.Caller.RootID), in.Caller.TaskID,
		in.Caller.SessionKey, string(in.Action), in.Reason,
	)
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
