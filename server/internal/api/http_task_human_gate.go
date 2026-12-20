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

// handleKanbanTaskHumanGate is the dedicated approve/reject endpoint (D4).
// A normal comment endpoint deliberately cannot decide a gate.
func (h *HTTPHandler) handleKanbanTaskHumanGate(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	actor, ok := h.humanGateActor(w, r)
	if !ok {
		return
	}
	taskID := chi.URLParam(r, "id")
	var req struct {
		RootID    string `json:"root_id"`
		NodeID    string `json:"node_id"`
		Decision  string `json:"decision"`
		CommentID string `json:"comment_id"`
		// Note 是审批附言：批准时作为补充交给下一轮（route 模式下由 Router
		// 决定怎么执行）；普通输入框仍然禁用来路不明的自由文本。
		Note string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	runflowNode, err := svc.ResolveWorkflowHumanGateAs(r.Context(), req.RootID, taskID, req.NodeID, req.Decision, req.CommentID, req.Note, actor)
	if err != nil {
		switch {
		case errors.Is(err, kanban.ErrWorkflowHumanGateAlreadyDecided), errors.Is(err, kanban.ErrWorkflowHumanGateNotWaiting),
			errors.Is(err, kanban.ErrRunflowNodeNotActionable):
			respondError(w, http.StatusConflict, err)
		case errors.Is(err, kanban.ErrRunflowNodeNotFound):
			respondError(w, http.StatusNotFound, err)
		case strings.Contains(err.Error(), "invalid") || strings.Contains(err.Error(), "required"):
			respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		default:
			respondError(w, http.StatusBadRequest, err)
		}
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"node_run": runflowNode})
}

// humanGateActor 定审批身份与准入。
//
// 规则（2026-12-16 决策）：审批权属于主控用户，不属于 agent。带
// X-MindFS-Caller-Token 的请求一律 403 —— 那是 agent 工具面，agent 不能自批
// 自己卡住的门。本机浏览器不带 actor；外部 CLI 走本地头，落 cli:<user> 审计。
func (h *HTTPHandler) humanGateActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	if strings.TrimSpace(r.Header.Get(callerTokenHeaderName)) != "" {
		respondError(w, http.StatusForbidden,
			errors.New("caller-token agents may not decide human gates; ask the operator to approve"))
		return "", false
	}
	if strings.TrimSpace(r.Header.Get(localHeaderName)) == localHeaderValue {
		user := strings.TrimSpace(h.approvalUserID())
		if user == "" {
			user = "local"
		}
		return "cli:" + user, true
	}
	return "", true
}
