package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/session"
)

const maxSessionWakePromptRunes = 10000

type sessionWakeScheduleRequest struct {
	After  string `json:"after"`
	Prompt string `json:"prompt"`
}

func (h *HTTPHandler) handleLocalAgentSessionWake(w http.ResponseWriter, r *http.Request) {
	id, ok := sessionCaller(r)
	if !ok || id.Role != agentgw.RoleChat || id.UserID == "" || id.SessionKey == "" || id.RootID == "" ||
		id.TaskID != "" || id.RunflowID != "" || id.RunflowNodeID != "" || h.AppContext == nil ||
		id.UserID != h.AppContext.RuntimeUserID() || id.NodeName != h.NodeName {
		respondError(w, http.StatusForbidden, errors.New("session wake requires the current managed chat session"))
		return
	}
	if r.URL.Query().Get("root") != "" || r.URL.Query().Get("key") != "" || r.URL.Query().Get("node") != "" {
		respondError(w, http.StatusBadRequest, errors.New("session wake target is derived from the managed caller"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		wake, err := h.AppContext.GetSessionWake(r.Context(), id.RootID, id.SessionKey)
		writeSessionWakeResult(w, wake, err)
	case http.MethodPost:
		if !h.localGuard(w, r, true) {
			return
		}
		var req sessionWakeScheduleRequest
		decoder := json.NewDecoder(io.LimitReader(r.Body, localMaxBody))
		if err := decoder.Decode(&req); err != nil {
			respondError(w, http.StatusBadRequest, errors.New("invalid session wake request"))
			return
		}
		after, err := time.ParseDuration(strings.TrimSpace(req.After))
		if err != nil || after <= 0 || strings.TrimSpace(req.Prompt) == "" || utf8.RuneCountInString(req.Prompt) > maxSessionWakePromptRunes {
			respondError(w, http.StatusBadRequest, errors.New("after must be positive and prompt must contain 1 to 10000 characters"))
			return
		}
		wake, err := h.AppContext.ScheduleSessionWake(r.Context(), id.RootID, id.SessionKey, after, req.Prompt)
		writeSessionWakeResult(w, wake, err)
	case http.MethodDelete:
		if !h.localGuard(w, r, true) {
			return
		}
		wakeID := strings.TrimSpace(r.URL.Query().Get("id"))
		if wakeID == "" {
			respondError(w, http.StatusBadRequest, errors.New("session wake id is required"))
			return
		}
		wake, err := h.AppContext.CancelSessionWake(r.Context(), id.RootID, id.SessionKey, wakeID)
		writeSessionWakeResult(w, wake, err)
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		respondError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
	}
}

func (h *HTTPHandler) handleSessionWakeWeb(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.RuntimeUserID() == "" {
		respondError(w, http.StatusUnauthorized, errors.New("authenticated user required"))
		return
	}
	root, key := strings.TrimSpace(r.URL.Query().Get("root")), strings.TrimSpace(chi.URLParam(r, "key"))
	if root == "" || key == "" {
		respondError(w, http.StatusBadRequest, errors.New("root and session key are required"))
		return
	}
	if r.Method == http.MethodGet {
		wake, err := h.AppContext.GetSessionWake(r.Context(), root, key)
		writeSessionWakeResult(w, wake, err)
		return
	}
	if r.Method == http.MethodDelete {
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			respondError(w, http.StatusBadRequest, errors.New("session wake id is required"))
			return
		}
		wake, err := h.AppContext.CancelSessionWake(r.Context(), root, key, id)
		writeSessionWakeResult(w, wake, err)
		return
	}
	w.Header().Set("Allow", "GET, DELETE")
	respondError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
}

func writeSessionWakeResult(w http.ResponseWriter, wake *session.SessionWake, err error) {
	if err != nil {
		switch {
		case errors.Is(err, ErrSessionWakeConflict):
			respondError(w, http.StatusConflict, err)
		case errors.Is(err, ErrSessionWakeUnavailable):
			respondError(w, http.StatusForbidden, err)
		default:
			respondError(w, http.StatusInternalServerError, err)
		}
		return
	}
	respondJSON(w, http.StatusOK, wake)
}
