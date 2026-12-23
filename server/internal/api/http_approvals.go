package api

import (
	"errors"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// approvalUserID 返回当前运行期账户。
func (h *HTTPHandler) approvalUserID() string {
	if h.AppContext != nil {
		if uid := strings.TrimSpace(h.AppContext.RuntimeUserID()); uid != "" {
			return uid
		}
	}
	return ""
}

// respondApprovalCode 写 §4.1 约定的 {error, code} 形状：前端/CLI 按 code 判语义，
// 不依赖 error 文案。审批域的所有错误响应都必须带 code。
func respondApprovalCode(w http.ResponseWriter, status int, code string) {
	respondJSON(w, status, map[string]any{"error": code, "code": code})
}

func respondApprovalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agentgw.ErrApprovalStoreNotReady):
		respondApprovalCode(w, http.StatusNotImplemented, "approval_store_not_ready")
	case errors.Is(err, agentgw.ErrApprovalNotFound):
		respondApprovalCode(w, http.StatusNotFound, "approval_not_found")
	case errors.Is(err, agentgw.ErrApprovalAlreadyDecided):
		respondApprovalCode(w, http.StatusConflict, "approval_already_decided")
	case errors.Is(err, agentgw.ErrApprovalDecisionConflict):
		respondApprovalCode(w, http.StatusConflict, "approval_decision_conflict")
	case errors.Is(err, agentgw.ErrApprovalExpired):
		respondApprovalCode(w, http.StatusGone, "approval_expired")
	case errors.Is(err, agentgw.ErrPreconditionFailed):
		respondApprovalCode(w, http.StatusConflict, "precondition_failed")
	case errors.Is(err, agentgw.ErrUnsupportedActionKind):
		respondApprovalCode(w, http.StatusUnprocessableEntity, "unsupported_action_kind")
	case errors.Is(err, agentgw.ErrApprovalExecutionUnknown):
		respondApprovalCode(w, http.StatusConflict, "approval_execution_unknown")
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}

func (h *HTTPHandler) pendingAskApprovalLifecycle() *kanban.PendingAskApprovalLifecycle {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil
	}
	return kanban.NewPendingAskApprovalLifecycle(h.AppContext.Kanban, h.approvalUserID)
}

func respondPendingAskApprovalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kanban.ErrPendingAskNotFound):
		respondApprovalCode(w, http.StatusConflict, "approval_pending_ask_missing")
	case errors.Is(err, kanban.ErrPendingAskUnauthorized):
		respondApprovalCode(w, http.StatusForbidden, "approval_forbidden")
	case errors.Is(err, kanban.ErrPendingAskExpired):
		respondApprovalError(w, agentgw.ErrApprovalExpired)
	case errors.Is(err, kanban.ErrPendingAskNotOpen), errors.Is(err, kanban.ErrPendingAskAlreadyClaimed):
		respondApprovalError(w, agentgw.ErrApprovalAlreadyDecided)
	case errors.Is(err, kanban.ErrPendingAskExecutionUnknown):
		respondApprovalError(w, agentgw.ErrApprovalExecutionUnknown)
	case errors.Is(err, kanban.ErrPendingAskDecisionConflict):
		respondApprovalError(w, agentgw.ErrApprovalDecisionConflict)
	case errors.Is(err, kanban.ErrPendingAskStoreNotReady):
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
	default:
		respondApprovalError(w, err)
	}
}
