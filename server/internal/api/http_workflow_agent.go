package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/mindfs"

	"github.com/go-chi/chi/v5"
)

const workflowAgentBodyLimit = 1 << 20

// handleWorkflowDraftSnapshot is the read-only façade an Agent uses before
// producing a typed patch. It exposes no credentials and grants no write power.
func (h *HTTPHandler) handleWorkflowDraftSnapshot(w http.ResponseWriter, r *http.Request) {
	stores := h.workflowDraftReadStores()
	if len(stores) == 0 || stores[0] == nil {
		_, ok := h.workflowStore(w)
		if !ok {
			return
		}
	}
	var draft mindfs.WorkflowDraft
	found := false
	for _, s := range stores {
		if s == nil {
			continue
		}
		d, err := s.GetDraft(r.Context(), chi.URLParam(r, "id"))
		if err == nil {
			draft = d
			found = true
			break
		}
		if !errors.Is(err, mindfs.ErrDraftNotFound) {
			respondWorkflowReadFailure(w, err, mindfs.ErrDraftNotFound)
			return
		}
	}
	if !found {
		respondWorkflowReadFailure(w, mindfs.ErrDraftNotFound, mindfs.ErrDraftNotFound)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"draft": draft, "limits": workflowPatchLimits()})
}

// respondWorkflowReadFailure distinguishes "absent" from "unreadable". A
// corrupted store or decode failure must not be reported as a missing resource.
func respondWorkflowReadFailure(w http.ResponseWriter, err, notFound error) {
	if errors.Is(err, notFound) {
		respondError(w, http.StatusNotFound, err)
		return
	}
	respondError(w, http.StatusInternalServerError, err)
}

func workflowPatchLimits() map[string]any {
	return map[string]any{
		"max_operations": mindfs.WorkflowPatchMaxOperations,
		"max_nodes":      mindfs.WorkflowPatchMaxNodes,
		"max_node_bytes": mindfs.WorkflowPatchMaxNodeBytes,
	}
}

// decodeWorkflowAgentJSON enforces the body cap before decoding. A streaming
// json.Decoder would stop at the end of the first value and never notice
// trailing padding, so the whole body is bounded and size-checked first.
func decodeWorkflowAgentJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, workflowAgentBodyLimit+1))
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("cannot read request body"))
		return false
	}
	if len(body) > workflowAgentBodyLimit {
		respondError(w, http.StatusRequestEntityTooLarge, errInvalidRequest(fmt.Sprintf("request body exceeds %d bytes", workflowAgentBodyLimit)))
		return false
	}
	if allowEmpty && len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	if err := json.Unmarshal(body, dst); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return false
	}
	return true
}

func decodeWorkflowPatch(w http.ResponseWriter, r *http.Request) (mindfs.WorkflowPatch, bool) {
	var patch mindfs.WorkflowPatch
	if !decodeWorkflowAgentJSON(w, r, &patch, false) {
		return patch, false
	}
	return patch, true
}

func respondWorkflowPatchFailure(w http.ResponseWriter, err error) {
	var patchErr *mindfs.WorkflowPatchError
	switch {
	case errors.As(err, &patchErr):
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "workflow patch invalid", "issues": patchErr.Issues})
	case errors.Is(err, mindfs.ErrDraftConflict):
		respondJSON(w, http.StatusConflict, map[string]any{"error": mindfs.ErrDraftConflict.Error()})
	case errors.Is(err, mindfs.ErrRunConflict):
		respondJSON(w, http.StatusConflict, map[string]any{"error": mindfs.ErrRunConflict.Error()})
	case errors.Is(err, mindfs.ErrPublishStale):
		respondJSON(w, http.StatusConflict, map[string]any{"error": mindfs.ErrPublishStale.Error()})
	case errors.Is(err, mindfs.ErrDraftNotFound), errors.Is(err, mindfs.ErrRunflowNotFound),
		errors.Is(err, mindfs.ErrPublishProposalNotFound), errors.Is(err, mindfs.ErrVersionNotFound):
		respondError(w, http.StatusNotFound, err)
	default:
		respondError(w, http.StatusBadRequest, err)
	}
}

func (h *HTTPHandler) handleWorkflowDraftPatchValidate(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowWriteStore(w)
	if !ok {
		return
	}
	patch, ok := decodeWorkflowPatch(w, r)
	if !ok {
		return
	}
	d, err := s.GetDraft(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		respondWorkflowReadFailure(w, err, mindfs.ErrDraftNotFound)
		return
	}
	if strings.TrimSpace(patch.BaseRevision) != d.Revision {
		respondJSON(w, http.StatusConflict, map[string]any{"error": mindfs.ErrDraftConflict.Error(), "current_revision": d.Revision})
		return
	}
	diff, issues, err := mindfs.ValidateWorkflowPatch(d.Graph, patch)
	if err != nil {
		if len(issues) > 0 {
			respondWorkflowPatchFailure(w, err)
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	payload := map[string]any{"diff": diff}
	// The reviewer may accept only part of a proposal. Re-checking that subset
	// needs the same static dry-run the authoring gateway returns, computed from
	// the server's candidate graph rather than a client-side copy.
	if candidate, _, candidateIssues := mindfs.ApplyWorkflowPatchToGraph(d.Graph, patch, nil); len(candidateIssues) == 0 {
		dry, _ := mindfs.RunWorkflowDryRun(mindfs.WorkflowDryRunInput{Graph: candidate})
		payload["dry_run"] = dry
	}
	respondJSON(w, http.StatusOK, payload)
}

func (h *HTTPHandler) handleWorkflowDraftPatchApply(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowWriteStore(w)
	if !ok {
		return
	}
	patch, ok := decodeWorkflowPatch(w, r)
	if !ok {
		return
	}
	d, diff, err := s.ApplyWorkflowDraftPatch(r.Context(), chi.URLParam(r, "id"), patch)
	if err != nil {
		if errors.Is(err, mindfs.ErrDraftConflict) {
			respondJSON(w, http.StatusConflict, map[string]any{
				"error":            err.Error(),
				"current":          d,
				"current_revision": d.Revision,
			})
			return
		}
		respondWorkflowPatchFailure(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"draft": d, "diff": diff})
}

// handleWorkflowPublishProposalList 只读历史 proposal（写端点已随发布审批
// 清理移除；保留读取是为了旧记录仍可见）。
func (h *HTTPHandler) handleWorkflowPublishProposalList(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowStore(w)
	if !ok {
		return
	}
	items, err := s.ListPublishProposals(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		respondWorkflowReadFailure(w, err, mindfs.ErrDraftNotFound)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *HTTPHandler) handleWorkflowDryRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Graph          mindfs.WorkflowDefinition    `json:"graph"`
		Outputs        map[string]map[string]any    `json:"outputs"`
		LoopState      map[string]*mindfs.LoopState `json:"loop_state"`
		NodeStates     map[string]string            `json:"node_states"`
		SelectedRoutes map[string]string            `json:"selected_routes"`
	}
	if !decodeWorkflowAgentJSON(w, r, &req, false) {
		return
	}
	result, err := mindfs.RunWorkflowDryRun(mindfs.WorkflowDryRunInput{
		Graph: req.Graph, Outputs: req.Outputs, LoopState: req.LoopState,
		NodeStates: req.NodeStates, SelectedRoutes: req.SelectedRoutes,
	})
	if err != nil {
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "result": result})
		return
	}
	respondJSON(w, http.StatusOK, result)
}
