package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// serveLocalAgentTaskEscalate implements the dedicated worker escalation entry:
// fire-and-yield into the coordinate router when possible, otherwise create an
// L3 approval card so the request is never silently dropped.
func (h *HTTPHandler) serveLocalAgentTaskEscalate(
	w http.ResponseWriter,
	r *http.Request,
	identity agentgw.CallerIdentity,
	isLocal bool,
	taskID string,
	body []byte,
) {
	if r.Method != http.MethodPost {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"error": "escalate requires POST"})
		return
	}
	if !isLocal {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "escalate is only supported on the local node"})
		return
	}
	var payload struct {
		RootID string         `json:"root_id"`
		Root   string         `json:"root"`
		Action string         `json:"action"`
		Target map[string]any `json:"target"`
		Params map[string]any `json:"params"`
		Reason string         `json:"reason"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "invalid json body"})
			return
		}
	}
	action := strings.TrimSpace(payload.Action)
	reason := strings.TrimSpace(payload.Reason)
	if action == "" || reason == "" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "escalate requires action and reason"})
		return
	}
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"error": "kanban service not available"})
		return
	}
	rootID := firstNonEmpty(payload.RootID, payload.Root, r.URL.Query().Get("root"), r.URL.Query().Get("root_id"), identity.RootID)

	fallbackReason := h.AppContext.Kanban.WorkerEscalationFallbackReason(rootID, action)
	if fallbackReason != "" && rootID == identity.RootID && taskID == identity.TaskID {
		p, err := h.AppContext.Kanban.ProjectPilotPreflight(r.Context(), rootID, taskID)
		if err == nil && p.Pilot.Eligible && p.Owner == kanban.ProjectCutoverSideProject && p.MainSameGeneration && !p.Frozen {
			fallbackReason = ""
		}
	}
	if fallbackReason == "" {
		event, err := h.AppContext.Kanban.AppendWorkerRequestEvent(r.Context(), rootID, taskID, "", "",
			kanban.WorkerRequestPayload{
				WorkerSessionKey: identity.SessionKey,
				RequestedAction:  action,
				Target:           payload.Target,
				Params:           payload.Params,
				Reason:           reason,
			})
		if err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusAccepted, map[string]any{
			"action_status":    "escalated",
			"event_id":         event.ID,
			"task_id":          taskID,
			"requested_action": action,
			"yield_required":   true,
			"exit_code":        11,
			"message":          "escalated to project router; end this turn and yield control to the router",
		})
		return
	}

	fallback := map[string]any{
		"action_status":    "pending_approval",
		"task_id":          taskID,
		"requested_action": action,
		"fallback_reason":  fallbackReason,
		"exit_code":        12,
		"message":          "router cannot take this action; created L3 user approval instead",
	}
	if h.ApprovalCreator == nil {
		writeJSONStatus(w, http.StatusNotImplemented, map[string]any{
			"error":            "approval_store_not_ready",
			"action_status":    "fail_closed",
			"task_id":          taskID,
			"requested_action": action,
			"fallback_reason":  fallbackReason,
			"exit_code":        13,
			"message":          "router cannot take this action and approval store is not ready",
		})
		return
	}
	approvalID, err := h.ApprovalCreator.CreateTaskApproval(r.Context(), kanban.TaskApprovalRequest{
		UserID:        identity.UserID,
		OriginNode:    identity.NodeName,
		OriginRootID:  rootID,
		OriginTaskID:  taskID,
		OriginSession: identity.SessionKey,
		CallerRole:    string(identity.Role),
		CallerAgent:   identity.Agent,
		TargetRootID:  rootID,
		ActionKind:    action,
		Summary:       "worker requests " + action,
		Reason:        reason,
		Payload:       mergeEscalatePayload(payload.Target, payload.Params),
	})
	if err != nil {
		status, code := approvalCreateFailure(err)
		body := map[string]any{"error": err.Error()}
		if status != http.StatusInternalServerError {
			body["code"] = code
		}
		writeJSONStatus(w, status, body)
		return
	}
	fallback["approval_id"] = approvalID
	writeJSONStatus(w, http.StatusAccepted, fallback)
}

func mergeEscalatePayload(target, params map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range target {
		out[key] = value
	}
	if len(params) > 0 {
		out["params"] = params
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
