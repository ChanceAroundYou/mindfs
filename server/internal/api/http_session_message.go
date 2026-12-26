package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// maxSessionMessageHopDepth resolves the effective hop limit: 0 uses the
// default, anything above the configured ceiling is clamped down.
func (h *HTTPHandler) maxSessionMessageHopDepth() int {
	depth := h.MaxHopDepth
	if depth <= 0 {
		return agentgw.DefaultMaxHopDepth
	}
	if depth > agentgw.MaxConfiguredHopDepth {
		return agentgw.MaxConfiguredHopDepth
	}
	return depth
}

func (h *HTTPHandler) handleSessionUserMessage(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RootID           string                  `json:"root_id"`
		Message          string                  `json:"message"`
		RequestID        string                  `json:"request_id"`
		InterventionKind string                  `json:"intervention_kind"`
		LinkProjects     SessionLinkBinding      `json:"session_link_projects"`
		LinkTarget       string                  `json:"session_link_target"`
		Sender           *session.ExchangeSender `json:"sender"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		respondError(w, http.StatusBadRequest, errInvalidRequest("one JSON object required"))
		return
	}
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	input.RootID = strings.TrimSpace(input.RootID)
	if input.RootID == "" || key == "" || strings.TrimSpace(input.Message) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id, session key and message required"))
		return
	}
	if input.LinkProjects != (SessionLinkBinding{}) || input.LinkTarget != "" || lifecycleForwarded(r) {
		if !h.validSessionLink(r, input.LinkTarget, input.Sender, input.RootID, key, input.LinkProjects) {
			writeLifecycleFailure(w, http.StatusForbidden, "session_link_denied", "recipient rejected the node identity or session link")
			return
		}
	}
	current, _, err := h.service().GetSession(r.Context(), usecase.GetSessionInput{RootID: input.RootID, Key: key})
	if err != nil || current == nil {
		respondError(w, http.StatusNotFound, errInvalidRequest("session not found"))
		return
	}
	// 任务绑定会话不接受 agent 旁路消息：防止绕过 Task Router。人类 UI（nil sender）
	// 不受此限。
	if input.Sender != nil && strings.TrimSpace(current.TaskID) != "" {
		respondJSON(w, http.StatusConflict, map[string]any{
			"error":   "target session is bound to a kanban task; use mindfs task message instead",
			"code":    "target_is_task_session",
			"task_id": current.TaskID,
			"hint":    "mindfs task message",
		})
		return
	}
	// 防环：来源跳数超过上限即拒绝。
	if input.Sender != nil {
		limit := h.maxSessionMessageHopDepth()
		if input.Sender.HopDepth > limit {
			respondJSON(w, http.StatusConflict, map[string]any{
				"error":         "agent message hop_depth exceeds limit",
				"code":          "loop_limit_exceeded",
				"hop_depth":     input.Sender.HopDepth,
				"max_hop_depth": limit,
			})
			return
		}
	}
	agentName := session.InferAgentFromSession(current)
	if current.Type != session.TypeChat || current.ClosedAt != nil || agentName == "" {
		respondError(w, http.StatusConflict, errInvalidRequest("an open chat session with an agent is required"))
		return
	}
	ws := &WSHandler{AppContext: h.AppContext}
	planRequested, content := parsePlanMessage(input.Message)
	if strings.TrimSpace(content) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("message required"))
		return
	}
	requestID := strings.TrimSpace(input.RequestID)
	if requestID == "" {
		requestID = "cli-" + time.Now().UTC().Format("20060102150405.000000000")
	}
	var outcome directInterventionOutcome
	if input.Sender == nil {
		var apiErr *directInterventionAPIError
		outcome, apiErr = applySessionDirectIntervention(r.Context(), h.AppContext, directInterventionAPIInput{
			RootID: input.RootID, SessionKey: key, Content: content,
			Source: kanban.DirectInterventionSourceHTTP, Kind: input.InterventionKind,
			RequestID: requestID, At: time.Now().UTC(),
		})
		if apiErr != nil {
			respondJSON(w, apiErr.Status, map[string]any{"error": apiErr.Message, "code": apiErr.Code})
			return
		}
		if outcome.Managed && outcome.StopHandled {
			payload := map[string]any{
				"root_id": input.RootID, "session_key": key, "request_id": requestID,
				"turn_seq": 0, "queued": false, "stopped": true, "hop_depth": 0,
			}
			addDirectInterventionFields(payload, outcome)
			respondJSON(w, http.StatusAccepted, payload)
			return
		}
		if outcome.Managed && !outcome.RecordCreated {
			payload := map[string]any{
				"root_id": input.RootID, "session_key": key, "request_id": requestID,
				"turn_seq": 0, "queued": false, "stopped": false, "hop_depth": 0,
			}
			addDirectInterventionFields(payload, outcome)
			respondJSON(w, http.StatusAccepted, payload)
			return
		}
	}
	if planRequested && !current.PlanMode {
		manager, err := h.AppContext.GetSessionManager(input.RootID)
		if err == nil {
			err = manager.UpdatePlanMode(r.Context(), current, true)
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, err)
			return
		}
		current.PlanMode = true
		ws.switchSessionRuntimePlanMode(r.Context(), key, current, true)
		ws.broadcastSessionMetaUpdated(input.RootID, current)
	}
	now := time.Now().UTC()
	job := sessionMessageJob{
		RootID: input.RootID, Key: key, RequestID: requestID,
		RuntimeRootPath: sessionRuntimeRootPath(current),
		SessionType:     current.Type, SessionName: current.Name,
		ClientCtx: parseClientContext(nil, input.RootID),
		Sender:    input.Sender,
		User: PendingUserMessage{
			Agent: agentName, Model: current.Model,
			Mode: session.InferModeFromSession(current), Effort: session.InferEffortFromSession(current),
			FastService: session.InferFastServiceFromSession(current), PlanMode: current.PlanMode,
			Content: content, Timestamp: now, Sender: input.Sender,
		},
	}
	if outcome.Managed && outcome.Record != nil {
		job.DirectInterventionKind = outcome.Record.Kind
	}
	// The turn is dispatched asynchronously, so this is the next exchange seq
	// it will most likely land on (max existing + 1), not a confirmed value.
	// Compute it before submit: the worker mutates the manager's session pointer.
	nextTurnSeq := 1
	for _, exchange := range current.Exchanges {
		if exchange.Seq >= nextTurnSeq {
			nextTurnSeq = exchange.Seq + 1
		}
	}
	queued := ws.submitSessionMessage(job)
	hopDepth := 0
	if input.Sender != nil {
		hopDepth = input.Sender.HopDepth
	}
	turnSeq := 0
	if !queued {
		turnSeq = nextTurnSeq
	}
	payload := map[string]any{
		"root_id": input.RootID, "session_key": key, "request_id": requestID,
		"turn_seq": turnSeq, "queued": queued, "hop_depth": hopDepth,
	}
	if outcome.Managed {
		payload["stopped"] = false
		addDirectInterventionFields(payload, outcome)
	}
	respondJSON(w, http.StatusAccepted, payload)
}
