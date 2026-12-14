package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/dispatchjob"
)

type routerNodeDoer struct {
	router *agentgw.Router
}

func (d routerNodeDoer) DoNodeHeaders(ctx context.Context, userID, targetNode, method, path string, body []byte, headers map[string]string) (int, []byte, error) {
	resp, err := d.router.DoNodeHeaders(ctx, userID, targetNode, method, path, body, headers)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, resp.Body, nil
}

// handleLocalAgentDispatch is the origin seam for `mindfs dispatch --node`.
// The CLI never talks to the target directly; it hands the request to its own
// daemon, which owns the node table and the link token.
func (h *HTTPHandler) handleLocalAgentDispatch(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	node := strings.TrimSpace(r.URL.Query().Get("node"))
	if node == "" {
		respondError(w, http.StatusBadRequest, errors.New("node query parameter is required"))
		return
	}
	if h.AgentRouter == nil && !h.isLocalDispatchNode(node) {
		respondError(w, http.StatusServiceUnavailable, errors.New("agent router unavailable on this node"))
		return
	}
	var req dispatchjob.Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	origin := strings.TrimSpace(h.NodeName)
	if origin == "" {
		origin = strings.TrimSpace(h.NodeID)
	}
	rr := dispatchjob.RemoteRequest{
		Node:   node,
		User:   identity.UserID,
		Origin: origin,
		Body:   req,
	}
	if h.isLocalDispatchNode(node) {
		respondDispatchReceipt(w, dispatchjob.SubmitLocal(h.DispatchJobs, rr))
		return
	}
	respondDispatchReceipt(w, dispatchjob.SubmitRemote(r.Context(), routerNodeDoer{router: h.AgentRouter}, dispatchjob.RemoteOptions{
		NodeToken: h.DispatchNodeToken,
	}, rr))
}

// respondDispatchReceipt returns 202 for an accepted-but-running job and 200 for
// a terminal receipt (preflight failure, unreachable or incompatible node).
func respondDispatchReceipt(w http.ResponseWriter, receipt map[string]any) {
	code := http.StatusOK
	if status, _ := receipt["status"].(string); strings.EqualFold(status, "running") {
		code = http.StatusAccepted
	}
	respondJSON(w, code, receipt)
}

// handleLocalAgentDispatchPoll serves one poll slice for a dispatch submitted
// through handleLocalAgentDispatch. The CLI long-polls here in slices instead
// of holding the submit request open for the whole harness run, so a slow
// dispatch is no longer clipped by the shared HTTP client timeout.
func (h *HTTPHandler) handleLocalAgentDispatchPoll(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	jobID := strings.TrimSpace(r.URL.Query().Get("job"))
	if jobID == "" {
		respondError(w, http.StatusBadRequest, errors.New("job query parameter is required"))
		return
	}
	node := strings.TrimSpace(r.URL.Query().Get("node"))
	if node == "" {
		node = "local"
	}
	if h.AgentRouter == nil && !h.isLocalDispatchNode(node) {
		respondError(w, http.StatusServiceUnavailable, errors.New("agent router unavailable on this node"))
		return
	}
	wait := dispatchjob.PollSlice
	if raw := strings.TrimSpace(r.URL.Query().Get("wait")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 && d < wait {
			wait = d
		}
	}
	origin := strings.TrimSpace(h.NodeName)
	if origin == "" {
		origin = strings.TrimSpace(h.NodeID)
	}
	rr := dispatchjob.RemoteRequest{
		Node:   node,
		User:   identity.UserID,
		Origin: origin,
	}
	if h.isLocalDispatchNode(node) {
		respondJSON(w, http.StatusOK, dispatchjob.PollLocal(h.DispatchJobs, rr, jobID, wait))
		return
	}
	respondJSON(w, http.StatusOK, dispatchjob.PollRemote(r.Context(), routerNodeDoer{router: h.AgentRouter}, dispatchjob.RemoteOptions{
		NodeToken: h.DispatchNodeToken,
	}, rr, jobID, wait))
}

// isLocalDispatchNode reports whether a --node target is this node. The daemon
// resolves this because the CLI cannot know node names offline.
func (h *HTTPHandler) isLocalDispatchNode(node string) bool {
	node = strings.TrimSpace(node)
	if node == "" {
		return false
	}
	if strings.EqualFold(node, "local") {
		return true
	}
	return (h.NodeID != "" && strings.EqualFold(node, h.NodeID)) ||
		(h.NodeName != "" && strings.EqualFold(node, h.NodeName))
}
