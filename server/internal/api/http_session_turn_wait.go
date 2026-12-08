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

// parseTurnWaitTimeout parses a Go duration or bare integer of seconds and
// clamps it into [turnWaitMinTimeout, turnWaitMaxTimeout]. Empty → default;
// unparseable non-empty input returns an error (400 Bad Request).
func parseTurnWaitTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return turnWaitDefaultTimeout, nil
	}
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		d = time.Duration(secs) * time.Second
	} else if parsed, err := time.ParseDuration(raw); err == nil {
		d = parsed
	} else {
		return 0, errInvalidRequest("invalid timeout: " + raw)
	}
	if d < turnWaitMinTimeout {
		return turnWaitMinTimeout, nil
	}
	if d > turnWaitMaxTimeout {
		return turnWaitMaxTimeout, nil
	}
	return d, nil
}

// resolveTurnWaitTimeout parses and clamps timeout, falling back to default on
// invalid input. Kept for internal helpers and unit tests.
func resolveTurnWaitTimeout(raw string) time.Duration {
	d, err := parseTurnWaitTimeout(raw)
	if err != nil {
		return turnWaitDefaultTimeout
	}
	return d
}

func (h *HTTPHandler) handleSessionTurnWait(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	requestID := strings.TrimSpace(chi.URLParam(r, "request_id"))
	if rootID == "" || key == "" || requestID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root, session key and request_id required"))
		return
	}
	timeout, err := parseTurnWaitTimeout(r.URL.Query().Get("timeout"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if h.AppContext == nil {
		respondJSON(w, http.StatusNotFound, map[string]any{
			"error": "turn not found",
			"code":  "turn_not_found",
		})
		return
	}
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
