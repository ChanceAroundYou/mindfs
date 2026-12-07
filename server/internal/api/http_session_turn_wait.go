package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Slice timers for the relay-safe turn wait. A single slice never exceeds the
// relay's 30s response-header timeout; production clamps to [1s, 20s], default
// 20s. Tests shrink them to milliseconds.
var (
	turnWaitMinTimeout     = 1 * time.Second
	turnWaitDefaultTimeout = 20 * time.Second
	turnWaitMaxTimeout     = 20 * time.Second
)

// resolveTurnWaitTimeout parses a Go duration or a bare integer of seconds and
// clamps it into [turnWaitMinTimeout, turnWaitMaxTimeout]. Empty → default.
func resolveTurnWaitTimeout(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return turnWaitDefaultTimeout
	}
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		d = time.Duration(secs) * time.Second
	} else if parsed, err := time.ParseDuration(raw); err == nil {
		d = parsed
	} else {
		return turnWaitDefaultTimeout
	}
	if d < turnWaitMinTimeout {
		return turnWaitMinTimeout
	}
	if d > turnWaitMaxTimeout {
		return turnWaitMaxTimeout
	}
	return d
}

func (h *HTTPHandler) handleSessionTurnWait(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	requestID := strings.TrimSpace(chi.URLParam(r, "request_id"))
	if rootID == "" || key == "" || requestID == "" {
		respondJSON(w, http.StatusNotFound, map[string]any{
			"error": "turn not found",
			"code":  "turn_not_found",
		})
		return
	}
	if h.AppContext == nil {
		respondJSON(w, http.StatusNotFound, map[string]any{
			"error": "turn not found",
			"code":  "turn_not_found",
		})
		return
	}
	timeout := resolveTurnWaitTimeout(r.URL.Query().Get("timeout"))
	start := time.Now()
	hub := h.AppContext.GetSessionStreamHub()
	outcome, ok := hub.WaitTurn(r.Context(), rootID, key, requestID, timeout)
	if !ok {
		respondJSON(w, http.StatusNotFound, map[string]any{
			"error": "turn not found",
			"code":  "turn_not_found",
		})
		return
	}
	outcome.ElapsedMS = time.Since(start).Milliseconds()
	respondJSON(w, http.StatusOK, outcome)
}
