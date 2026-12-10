package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/dispatchjob"
)

const dispatchNodeTokenHeader = "X-MindFS-Node-Token"

// dispatchRemoteGate is the single trust check for the execution surface.
//
// The endpoint runs native harnesses with local credentials, so it is closed by
// default. When enabled it requires the node link token; without a configured
// token it accepts only direct loopback requests, never relayed ones (a relay
// hides the real caller behind a loopback peer and an X-MindFS-Relay-Edge
// marker).
func (h *HTTPHandler) dispatchRemoteGate(w http.ResponseWriter, r *http.Request) bool {
	if !h.DispatchRemoteEnabled || h.DispatchJobs == nil {
		http.NotFound(w, r)
		return false
	}
	token := strings.TrimSpace(h.DispatchNodeToken)
	if token != "" {
		got := strings.TrimSpace(r.Header.Get(dispatchNodeTokenHeader))
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			respondError(w, http.StatusUnauthorized, errors.New("invalid node token"))
			return false
		}
		return true
	}
	if strings.TrimSpace(r.Header.Get("X-MindFS-Relay-Edge")) != "" {
		respondError(w, http.StatusForbidden, errors.New("relayed dispatch requires a configured node token"))
		return false
	}
	if !requestFromLoopback(r) {
		respondError(w, http.StatusForbidden, errors.New("dispatch requires a node token for non-loopback callers"))
		return false
	}
	return true
}

func (h *HTTPHandler) handleDispatchJobSubmit(w http.ResponseWriter, r *http.Request) {
	if !h.dispatchRemoteGate(w, r) {
		return
	}
	var req dispatchjob.Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	req.User = strings.TrimSpace(req.User)
	view, err := h.DispatchJobs.Submit(req)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusAccepted, view)
}

func (h *HTTPHandler) handleDispatchJobGet(w http.ResponseWriter, r *http.Request) {
	if !h.dispatchRemoteGate(w, r) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "job"))
	wait := time.Duration(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("wait")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			wait = d
		}
	}
	view, ok := h.DispatchJobs.Get(id, wait)
	if !ok {
		respondError(w, http.StatusNotFound, errors.New("dispatch job not found"))
		return
	}
	respondJSON(w, http.StatusOK, view)
}

func (h *HTTPHandler) handleDispatchJobCancel(w http.ResponseWriter, r *http.Request) {
	if !h.dispatchRemoteGate(w, r) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "job"))
	view, ok := h.DispatchJobs.Cancel(id)
	if !ok {
		respondError(w, http.StatusNotFound, errors.New("dispatch job not found"))
		return
	}
	respondJSON(w, http.StatusOK, view)
}

func requestFromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.Trim(r.RemoteAddr, "[]")
	}
	return isLoopbackHost(host)
}
