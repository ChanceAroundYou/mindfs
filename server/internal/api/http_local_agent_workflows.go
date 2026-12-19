package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// handleLocalAgentWorkflows is the workflow-domain gateway. Control-plane calls
// run in-process on the controller and go through AgentRouter.DoControlPlane on
// edge/worker nodes, preserving the worker external `/api/*` 403 boundary.
func (h *HTTPHandler) handleLocalAgentWorkflows(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	suffix := localAgentWorkflowSuffix(r)
	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	meta := parseLocalAgentGovernanceMeta(r, body)
	targetNode := strings.TrimSpace(r.URL.Query().Get("node"))
	// Workers author into their own workflows.local.json (publish relays to the
	// controller), so a self-targeted call must replay locally there too. Edges
	// keep forwarding: they own no data-plane workflow store.
	isLocal := localAgentIsLocalTarget(h, targetNode) && (h.localAgentIsController() || h.isWorkerNode())
	if isLocal && r.Method == http.MethodPost && strings.TrimSpace(suffix) == "" {
		body = defaultWorkflowCreateRoot(body, h.isWorkerNode(), identity.RootID)
	}

	workflowID := workflowIDFromSuffix(suffix)
	var approvalPrecondition map[string]any
	action := workflowActionFor(r.Method, suffix)
	if action == agentgw.ActionWorkflowPublish {
		draft, derivedAction, derr := h.resolveWorkflowPublishAction(r, isLocal, targetNode, identity.UserID, suffix, body)
		if derr != nil {
			respondError(w, http.StatusNotFound, derr)
			return
		}
		action = derivedAction
		body = ensureConfirmedRevision(body, draft.Revision)
		if action == agentgw.ActionWorkflowPublishGlobal || action == agentgw.ActionWorkflowPublishOverwrite {
			approvalPrecondition = map[string]any{
				"workflow_id":         workflowID,
				"scope":               workflowPublishScope(draft, body),
				"base_draft_revision": draft.Revision,
			}
		}
	}
	pin := agentgw.PolicyInput{
		Caller:       identity,
		Action:       action,
		TargetNode:   targetNode,
		TargetRootID: identity.RootID,
		Confirm:      meta.Confirm,
		Reason:       meta.Reason,
	}
	summary := "workflow " + string(action) + " " + workflowID
	if _, allowed := h.enforceLocalAgentPolicyWithPrecondition(w, r, pin, summary, map[string]any{"workflow_id": workflowID}, approvalPrecondition); !allowed {
		return
	}

	path := workflowDownstreamPath(suffix)
	if r.Method == http.MethodGet {
		path = workflowDownstreamGetPath(suffix)
	}
	if isLocal {
		h.replayLocalAgentRequest(w, r, path, body)
		return
	}
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent gateway router not available"))
		return
	}
	resp, rerr := h.AgentRouter.DoControlPlane(r.Context(), identity.UserID, r.Method, path, body)
	h.writeAgentResponse(w, resp, rerr)
}

// resolveWorkflowPublishAction reads the draft snapshot and decides between the
// free first project publish and the two L3 variants (global / overwrite).
func (h *HTTPHandler) resolveWorkflowPublishAction(
	r *http.Request,
	isLocal bool,
	targetNode, userID, suffix string,
	body []byte,
) (*kanban.WorkflowDraft, agentgw.ActionKind, error) {
	workflowID := workflowIDFromSuffix(suffix)
	draft, err := h.loadWorkflowDraft(r, isLocal, targetNode, userID, workflowID)
	if err != nil {
		return nil, "", err
	}
	scope := workflowPublishScope(draft, body)
	hasPublished, err := h.workflowHasPublishedVersions(r, isLocal, targetNode, userID, workflowID)
	if err != nil {
		return nil, "", err
	}
	switch {
	case scope == kanban.WorkflowScopeGlobal:
		return draft, agentgw.ActionWorkflowPublishGlobal, nil
	case hasPublished:
		return draft, agentgw.ActionWorkflowPublishOverwrite, nil
	default:
		return draft, agentgw.ActionWorkflowPublish, nil
	}
}

func (h *HTTPHandler) loadWorkflowDraft(r *http.Request, isLocal bool, targetNode, userID, workflowID string) (*kanban.WorkflowDraft, error) {
	if isLocal {
		s := h.workflowAuthoringStore()
		if s == nil {
			return nil, errInvalidRequest("workflow store unavailable")
		}
		draft, err := s.GetDraft(r.Context(), workflowID)
		if err != nil {
			return nil, err
		}
		return &draft, nil
	}
	if h.AgentRouter == nil {
		return nil, errInvalidRequest("agent gateway router not available")
	}
	resp, err := h.AgentRouter.DoControlPlane(r.Context(), userID, http.MethodGet, "/api/workflows/"+workflowID+"/snapshot", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Draft kanban.WorkflowDraft `json:"draft"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, err
	}
	return &payload.Draft, nil
}

func (h *HTTPHandler) workflowHasPublishedVersions(r *http.Request, isLocal bool, targetNode, userID, workflowID string) (bool, error) {
	if isLocal {
		for _, s := range h.workflowPublishedStores() {
			if s == nil {
				continue
			}
			has, err := s.HasPublishedVersions(r.Context(), workflowID)
			if err != nil {
				return false, err
			}
			if has {
				return true, nil
			}
		}
		return false, nil
	}
	if h.AgentRouter == nil {
		return false, errInvalidRequest("agent gateway router not available")
	}
	resp, err := h.AgentRouter.DoControlPlane(r.Context(), userID, http.MethodGet, "/api/workflows/published", nil)
	if err != nil {
		return false, err
	}
	var payload struct {
		Items []kanban.WorkflowVersion `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return false, err
	}
	for _, v := range payload.Items {
		if v.WorkflowID == workflowID {
			return true, nil
		}
	}
	return false, nil
}

// defaultWorkflowCreateRoot fills root_id from the caller's project when the
// caller lives in one. Only workers default it: their drafts must be project
// scoped, otherwise every publish is misclassified as global and needs L3
// approval. An operator without a project context keeps omitting it.
func defaultWorkflowCreateRoot(body []byte, worker bool, rootID string) []byte {
	rootID = strings.TrimSpace(rootID)
	if !worker || rootID == "" {
		return body
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return body
	}
	if current, _ := payload["root_id"].(string); strings.TrimSpace(current) != "" {
		return body
	}
	payload["root_id"] = rootID
	updated, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return updated
}

func workflowPublishScope(draft *kanban.WorkflowDraft, body []byte) string {
	if len(body) > 0 {
		var payload struct {
			Scope string `json:"scope"`
		}
		if json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Scope) == kanban.WorkflowScopeGlobal {
			return kanban.WorkflowScopeGlobal
		}
	}
	if draft != nil && strings.TrimSpace(draft.Graph.RootID) == "" {
		return kanban.WorkflowScopeGlobal
	}
	return kanban.WorkflowScopeProject
}

func ensureConfirmedRevision(body []byte, revision string) []byte {
	if strings.TrimSpace(revision) == "" {
		return body
	}
	var payload map[string]any
	if len(body) > 0 {
		if json.Unmarshal(body, &payload) != nil {
			return body
		}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if v, _ := payload["confirmed_revision"].(string); strings.TrimSpace(v) != "" {
		return body
	}
	payload["confirmed_revision"] = revision
	updated, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return updated
}

func workflowActionFor(method, suffix string) agentgw.ActionKind {
	if method == http.MethodGet || method == http.MethodHead {
		return agentgw.ActionRead
	}
	if method == http.MethodDelete {
		return agentgw.ActionWorkflowDelete
	}
	if method == http.MethodPut {
		return agentgw.ActionWorkflowCreate
	}
	switch {
	case suffix == "":
		return agentgw.ActionWorkflowCreate
	case strings.HasSuffix(suffix, "/patch/validate"), suffix == "/dry-run":
		return agentgw.ActionRead
	case strings.HasSuffix(suffix, "/patch/apply"):
		return agentgw.ActionWorkflowPatchApply
	case strings.HasSuffix(suffix, "/publish"):
		// overwritten by the dynamic publish rule before enforcement.
		return agentgw.ActionWorkflowPublish
	default:
		return agentgw.ActionWorkflowCreate
	}
}

func workflowIDFromSuffix(suffix string) string {
	trimmed := strings.Trim(strings.TrimSpace(suffix), "/")
	if trimmed == "" || trimmed == "dry-run" || trimmed == "available" {
		return ""
	}
	if idx := strings.Index(trimmed, "/"); idx >= 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func localAgentWorkflowSuffix(r *http.Request) string {
	const marker = "/local/api/agent/workflows"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.Trim(strings.TrimSpace(rest), "/")
	if rest == "" {
		return ""
	}
	return "/" + rest
}

func workflowDownstreamPath(suffix string) string {
	if suffix == "" {
		return "/api/workflows"
	}
	return "/api/workflows" + suffix
}

// workflowDownstreamGetPath maps a bare workflow id GET onto the draft snapshot
// endpoint; other GET suffixes already match their downstream route.
func workflowDownstreamGetPath(suffix string) string {
	trimmed := strings.Trim(strings.TrimSpace(suffix), "/")
	if trimmed != "" && !strings.Contains(trimmed, "/") &&
		trimmed != "available" && trimmed != "published" {
		return "/api/workflows/" + trimmed + "/snapshot"
	}
	return workflowDownstreamPath(suffix)
}
