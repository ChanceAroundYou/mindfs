package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("agent router unavailable on this node"))
		return
	}
	node := strings.TrimSpace(r.URL.Query().Get("node"))
	if node == "" {
		respondError(w, http.StatusBadRequest, errors.New("node query parameter is required"))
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
	receipt := dispatchjob.RunRemote(r.Context(), routerNodeDoer{router: h.AgentRouter}, dispatchjob.RemoteOptions{
		NodeToken: h.DispatchNodeToken,
	}, dispatchjob.RemoteRequest{
		Node:   node,
		User:   identity.UserID,
		Origin: origin,
		Body:   req,
	})
	respondJSON(w, http.StatusOK, receipt)
}
