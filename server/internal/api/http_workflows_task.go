package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// taskWorkflowStore resolves the root's own task SQLite store. Workflow runtime state is
// data-plane state and must never use the shared control-plane WorkflowStore.
func (h *HTTPHandler) taskWorkflowStore(w http.ResponseWriter, r *http.Request) (*kanban.Service, *kanban.TaskStore, string, bool) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return nil, nil, "", false
	}
	rootID := strings.TrimSpace(r.URL.Query().Get("root_id"))
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return nil, nil, "", false
	}
	if _, err := svc.Status(r.Context(), rootID, chi.URLParam(r, "id")); err != nil {
		respondError(w, http.StatusNotFound, err)
		return nil, nil, "", false
	}
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return nil, nil, "", false
	}
	return svc, store, rootID, true
}

func (h *HTTPHandler) handleTaskWorkflowRunGet(w http.ResponseWriter, r *http.Request) {
	_, store, _, ok := h.taskWorkflowStore(w, r)
	if !ok {
		return
	}
	taskID := chi.URLParam(r, "id")
	engine, err := store.TaskEngine(r.Context(), taskID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	if engine.Engine != kanban.EngineWorkflow || engine.WorkflowRunID == "" {
		respondError(w, http.StatusNotFound, kanban.ErrWorkflowRunNotFound)
		return
	}
	run, err := store.WorkflowRunByID(r.Context(), engine.WorkflowRunID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (h *HTTPHandler) handleTaskWorkflowRunEdit(w http.ResponseWriter, r *http.Request) {
	svc, store, rootID, ok := h.taskWorkflowStore(w, r)
	if !ok {
		return
	}
	var req struct {
		Revision int                       `json:"revision"`
		Graph    kanban.WorkflowDefinition `json:"graph"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	taskID := chi.URLParam(r, "id")
	engine, err := store.TaskEngine(r.Context(), taskID)
	if err != nil || engine.Engine != kanban.EngineWorkflow {
		respondError(w, http.StatusNotFound, kanban.ErrWorkflowRunNotFound)
		return
	}
	// 服务层编辑：未完成节点（fail/cancelled/unknown/waiting_user）放宽为可编辑，
	// 编辑即开新 NodeRun attempt 并继续调度；修订号由服务层返回权威值（编辑 +1，
	// 每个新建 attempt 的投影复位再 +1）。
	revision, err := svc.EditRunflowGraph(r.Context(), rootID, taskID, req.Revision, req.Graph)
	// 已完成节点的编辑是显式拒绝（422），不与修订号冲突（409）混在一起：
	// 前者说明图里哪些节点不可动，后者让客户端改用权威修订号重试。
	if errors.Is(err, kanban.ErrFrozenNodeEdit) {
		respondError(w, http.StatusUnprocessableEntity, err)
		return
	}
	if errors.Is(err, kanban.ErrRunConflict) {
		payload := map[string]any{"error": err.Error()}
		if run, readErr := store.WorkflowRunByID(r.Context(), engine.WorkflowRunID); readErr == nil {
			payload["current_revision"] = run.Revision
		}
		respondJSON(w, http.StatusConflict, payload)
		return
	}
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if err := svc.WakeWorkflowRun(r.Context(), rootID, taskID, "run_graph_edit"); err != nil {
		log.Printf("[workflow-run] wake after graph edit failed: %v", err)
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": revision})
}

// handleTaskWorkflowNodeRunRetry is the explicit D9 recovery action: it creates
// a new attempt linked to the failed/unknown NodeRun. It never rewrites the
// original row, its output, or the comment that was bound to it.
func (h *HTTPHandler) handleTaskWorkflowNodeRunRetry(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	var req struct {
		RootID string `json:"root_id"`
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	if strings.TrimSpace(req.RootID) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	nodeRun, err := svc.CreateWorkflowNodeAttempt(r.Context(), req.RootID, chi.URLParam(r, "id"), chi.URLParam(r, "nodeRunID"), req.Reason)
	if err != nil {
		switch {
		case errors.Is(err, kanban.ErrWorkflowNodeRunNotFound):
			respondError(w, http.StatusNotFound, err)
		case errors.Is(err, kanban.ErrWorkflowNodeRunNotActionable):
			respondError(w, http.StatusConflict, err)
		default:
			respondError(w, http.StatusBadRequest, err)
		}
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"node_run": nodeRun})
}

// handleTaskMigrateToWorkflow 把一个存量任务显式迁移到 WorkflowRun 引擎。
//
// 迁移是单向、显式的用户动作（spec「新旧执行模型互斥」）：成功后该任务的 legacy
// Stages 引擎不再推进；不带 version 时按任务现有 Stages 生成线性图快照。
func (h *HTTPHandler) handleTaskMigrateToWorkflow(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := chi.URLParam(r, "id")
	var req struct {
		RootID  string `json:"root_id"`
		Version string `json:"version"`
		Author  string `json:"author"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	if strings.TrimSpace(req.RootID) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	run, engine, err := svc.MigrateTaskToWorkflowRun(r.Context(), req.RootID, taskID, req.Version, req.Author)
	if err != nil {
		if errors.Is(err, kanban.ErrTaskAlreadyWorkflow) {
			respondJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "engine": engine})
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"run": run, "engine": engine})
}

// handleTaskEngineGet 返回任务的执行引擎绑定：前端据此决定是否展示运行视图入口。
func (h *HTTPHandler) handleTaskEngineGet(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	rootID := strings.TrimSpace(r.URL.Query().Get("root_id"))
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	engine, err := svc.TaskEngineFor(r.Context(), rootID, chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"engine": engine})
}
