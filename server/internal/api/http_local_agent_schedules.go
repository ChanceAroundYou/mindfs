package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
)

// handleLocalAgentSchedules is the scheduled-task gateway (data plane).
func (h *HTTPHandler) handleLocalAgentSchedules(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	suffix := localAgentScheduleSuffix(r)
	targetNode := strings.TrimSpace(r.URL.Query().Get("node"))
	isLocal := localAgentIsLocalTarget(h, targetNode)
	scheduleID := scheduleIDFromSuffix(suffix)

	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	meta := parseLocalAgentGovernanceMeta(r, body)
	pin := agentgw.PolicyInput{
		Caller:       identity,
		Action:       scheduleActionFor(r.Method, suffix),
		TargetNode:   targetNode,
		TargetRootID: queryOrBodyRoot(r, body, identity.RootID),
		TargetTaskID: scheduleID,
		Confirm:      meta.Confirm,
		Reason:       meta.Reason,
	}
	summary := "schedule " + string(pin.Action) + " " + scheduleID
	if _, allowed := h.enforceLocalAgentPolicy(w, r, pin, summary, map[string]any{"schedule_id": scheduleID}); !allowed {
		return
	}

	if isLocal {
		query, qerr := prepareLocalAgentForwardQuery(r.URL.RawQuery, true, identity.RootID, true)
		if qerr != nil {
			respondError(w, http.StatusBadRequest, qerr)
			return
		}
		body = defaultScheduledBodyRoot(body, identity.RootID)
		path := "/api/scheduled-agent-tasks" + scheduleDownstreamSuffix(suffix, r.Method)
		if query != "" {
			path += "?" + query
		}
		h.replayLocalAgentRequest(w, r, path, body)
		return
	}
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent gateway router not available"))
		return
	}
	query, qerr := prepareLocalAgentForwardQuery(r.URL.RawQuery, false, identity.RootID, false)
	if qerr != nil {
		respondError(w, http.StatusBadRequest, qerr)
		return
	}
	path := "/api/scheduled-agent-tasks" + scheduleDownstreamSuffix(suffix, r.Method)
	if query != "" {
		path += "?" + query
	}
	resp, rerr := h.AgentRouter.DoNode(r.Context(), identity.UserID, targetNode, r.Method, path, body)
	h.writeAgentResponse(w, resp, rerr)
}

func localAgentScheduleSuffix(r *http.Request) string {
	const marker = "/local/api/agent/schedules"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.Trim(strings.TrimSpace(rest), "/")
	if rest == "" {
		return ""
	}
	return "/" + rest
}

func scheduleIDFromSuffix(suffix string) string {
	trimmed := strings.Trim(strings.TrimSpace(suffix), "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.Index(trimmed, "/"); idx >= 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func scheduleActionFor(method, suffix string) agentgw.ActionKind {
	switch method {
	case http.MethodGet, http.MethodHead:
		return agentgw.ActionRead
	case http.MethodDelete:
		return agentgw.ActionScheduleDelete
	case http.MethodPut:
		return agentgw.ActionScheduleUpdate
	default:
		if strings.HasSuffix(suffix, "/run") {
			return agentgw.ActionScheduleRun
		}
		return agentgw.ActionScheduleCreate
	}
}

func scheduleDownstreamSuffix(suffix, method string) string {
	if suffix == "" {
		return ""
	}
	if method == http.MethodDelete {
		return suffix
	}
	return suffix
}

func defaultScheduledBodyRoot(body []byte, rootID string) []byte {
	if len(body) == 0 || strings.TrimSpace(rootID) == "" {
		return body
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return body
	}
	if _, hasRoot := payload["root_id"]; hasRoot {
		return body
	}
	payload["root_id"] = rootID
	updated, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return updated
}
