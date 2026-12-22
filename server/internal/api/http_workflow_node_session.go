package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

type workflowNodeSessionRequest struct {
	RunID      string `json:"run_id"`
	Operation  string `json:"operation"`
	SessionKey string `json:"session_key"`
	Reason     string `json:"reason"`
}

// handleTaskRunflowNodeSession 是 Node 详情里显式解绑/绑定/新建/恢复历史会话的用户入口。
// 运行中的节点先有界中断并确认停止，切换后递增绑定版本拒绝旧会话的迟到结果。
func (h *HTTPHandler) handleTaskRunflowNodeSession(w http.ResponseWriter, r *http.Request) {
	svc, _, rootID, ok := h.taskWorkflowStore(w, r)
	if !ok {
		return
	}
	var req workflowNodeSessionRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	operation := strings.ToLower(strings.TrimSpace(req.Operation))
	if operation == "" {
		operation = kanban.SessionOpBind
	}
	taskID := chi.URLParam(r, "id")
	nodeID := strings.TrimSpace(chi.URLParam(r, "nodeId"))
	if nodeID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("node_id required"))
		return
	}
	err := svc.ApplyRunNodeSession(
		r.Context(), rootID, taskID, req.RunID, nodeID, operation,
		strings.TrimSpace(req.SessionKey), strings.TrimSpace(req.Reason),
	)
	if err != nil {
		switch {
		case errors.Is(err, kanban.ErrRunflowNodeNotActionable):
			respondError(w, http.StatusConflict, err)
		default:
			respondError(w, http.StatusBadRequest, err)
		}
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *HTTPHandler) handleNodeSettings(w http.ResponseWriter, r *http.Request) {
	svc, _, root, ok := h.taskWorkflowStore(w, r)
	if !ok {
		return
	}
	var patch kanban.RunNodeSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil || patch.RunID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid node settings"))
		return
	}
	if err := svc.UpdateRunNodeSettings(r.Context(), root, chi.URLParam(r, "id"), chi.URLParam(r, "nodeId"), patch); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, kanban.ErrRunConflict) || errors.Is(err, kanban.ErrRunflowNodeNotActionable) {
			status = http.StatusConflict
		}
		respondError(w, status, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}
