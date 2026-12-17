package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// Workflow 契约的 inspect/save 端点（Runflow 改造 2026-12-17）：Workflow 是控制面
// 静态定义，保存走 CAS 修订号（in_place）或派生全新定义（as_new，不继承源的修订
// 或覆盖关系）。Runflow 的 inspect/edit 在 http_workflows_task.go——那是数据面，
// 按任务解析，只动运行快照，绝不回流定义。

func (h *HTTPHandler) handleWorkflowGet(w http.ResponseWriter, r *http.Request) {
	store, ok := h.workflowStore(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	wf, err := store.GetWorkflow(r.Context(), id)
	if err != nil {
		if errors.Is(err, kanban.ErrWorkflowNotFound) {
			respondError(w, http.StatusNotFound, err)
			return
		}
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"workflow": wf})
}

func (h *HTTPHandler) handleWorkflowSave(w http.ResponseWriter, r *http.Request) {
	store, ok := h.workflowStore(w)
	if !ok {
		return
	}
	var req struct {
		BaseRevision string                    `json:"base_revision"`
		Name         string                    `json:"name"`
		Author       string                    `json:"author"`
		SaveMode     string                    `json:"save_mode"`
		Graph        kanban.WorkflowDefinition `json:"graph"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	switch req.SaveMode {
	case "", kanban.WorkflowSaveModeInPlace:
	case kanban.WorkflowSaveModeAsNew:
	default:
		respondError(w, http.StatusBadRequest, errInvalidRequest("save_mode must be in_place or as_new"))
		return
	}
	id := chi.URLParam(r, "id")
	if _, err := store.GetWorkflow(r.Context(), id); err != nil {
		if errors.Is(err, kanban.ErrWorkflowNotFound) {
			respondError(w, http.StatusNotFound, err)
		} else {
			respondError(w, http.StatusInternalServerError, err)
		}
		return
	}
	// as_new 的源 ID 只是编辑起点：新对象从零修订起，不继承源的修订号或关系。
	targetID, baseRevision := id, req.BaseRevision
	if req.SaveMode == kanban.WorkflowSaveModeAsNew {
		targetID, baseRevision = "", ""
	}
	wf, err := store.SaveWorkflow(r.Context(), targetID, baseRevision, req.Name, req.Author, req.Graph)
	switch {
	case err == nil:
		respondJSON(w, http.StatusOK, map[string]any{"workflow": wf})
	case errors.Is(err, kanban.ErrWorkflowRevisionConflict):
		payload := map[string]any{"error": err.Error()}
		if current, readErr := store.GetWorkflow(r.Context(), id); readErr == nil {
			payload["current_revision"] = current.Revision
		}
		respondJSON(w, http.StatusConflict, payload)
	case errors.Is(err, kanban.ErrWorkflowNotFound):
		respondError(w, http.StatusNotFound, err)
	default:
		respondError(w, http.StatusBadRequest, err)
	}
}
