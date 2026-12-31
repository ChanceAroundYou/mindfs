package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/mindfs"

	"github.com/go-chi/chi/v5"
)

// handleKanbanTaskWorkflowPublish 是旧「固化 workflow」卡决定端点的薄兼容层
// （2026-12-21 起审批锚点迁到统一 pending_asks）。activity_id 直接当统一审批
// 记录 ID 用，决定经 AnswerWorkflowPublishApproval 执行 —— 与统一回答端点同
// 一条 CAS 与执行路径，不存在第二条绕过 CAS 的执行通道。
//
// 历史 Activity 影子卡（旧锚点）不再可决议：按 404 处理，只读留存；Router
// 重新发起会产生新的统一审批待办。revoke 按 reject 处理（统一端点只有
// approve/reject 两档）。
func (h *HTTPHandler) handleKanbanTaskWorkflowPublish(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := chi.URLParam(r, "id")
	var req struct {
		RootID     string `json:"root_id"`
		ActivityID string `json:"activity_id"`
		Decision   string `json:"decision"`
		Note       string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	rootID := strings.TrimSpace(req.RootID)
	askID := strings.TrimSpace(req.ActivityID)
	if rootID == "" || askID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id and activity_id are required"))
		return
	}
	approve, ok := publishCompatDecision(req.Decision)
	if !ok {
		respondError(w, http.StatusBadRequest, errInvalidRequest("decision must be approve, reject or revoke"))
		return
	}
	note := strings.TrimSpace(req.Note)
	if !approve {
		note = ""
	}
	final, err := svc.AnswerWorkflowPublishApproval(r.Context(), rootID, taskID, askID, approve, note, h.approvalUserID())
	if err != nil {
		switch {
		case errors.Is(err, mindfs.ErrPendingAskNotFound), errors.Is(err, mindfs.ErrWorkflowPublishNotFound):
			respondError(w, http.StatusNotFound, err)
		case errors.Is(err, mindfs.ErrPendingAskNotOpen), errors.Is(err, mindfs.ErrWorkflowPublishDecided),
			errors.Is(err, mindfs.ErrWorkflowPublishStale):
			respondError(w, http.StatusConflict, err)
		case errors.Is(err, mindfs.ErrPendingAskUnauthorized):
			respondError(w, http.StatusForbidden, err)
		case errors.Is(err, mindfs.ErrPendingAskExpired):
			respondError(w, http.StatusGone, err)
		case errors.Is(err, mindfs.ErrPendingAskInvalid):
			respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		default:
			respondError(w, http.StatusBadRequest, err)
		}
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ask": projectPendingAskAnswer(final)})
}

// publishCompatDecision 把旧端点的 decision 词汇映射到统一审批的 approve/reject。
func publishCompatDecision(decision string) (bool, bool) {
	switch strings.TrimSpace(decision) {
	case "approve":
		return true, true
	case "reject", "revoke":
		return false, true
	default:
		return false, false
	}
}
