package api

import (
	"errors"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
	"net/http"
	"net/url"
	"strings"
)

// browserToolSurfaceDenied 是 decide 的工具面门禁（§3.2）：带 caller token 或
// 本地 CLI 写头视为工具面调用，拒绝并写 403（防 agent 自批）。返回 true 表示已写响应。
// G-ZK 批次 6 删除 local CLI token 后，X-MindFS-Local 写头成为 CLI 工具面判据。
func (h *HTTPHandler) browserToolSurfaceDenied(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get(callerTokenHeaderName)) != "" ||
		strings.TrimSpace(r.Header.Get(localHeaderName)) == localHeaderValue {
		writeApprovalForbidden(w)
		return true
	}
	return false
}

func writeApprovalForbidden(w http.ResponseWriter) {
	respondJSON(w, http.StatusForbidden, map[string]any{
		"error": "self_approval_forbidden",
		"code":  "self_approval_forbidden",
	})
}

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

func (h *HTTPHandler) approvalBrowserOriginAllowed(r *http.Request) bool {
	if transferBrowserOriginAllowed(r) {
		return true
	}
	site := r.Header.Get("Sec-Fetch-Site")
	// Some proxies omit Fetch Metadata. Still require the exact configured HTTPS origin.
	if site != "" && site != "same-site" && site != "same-origin" {
		return false
	}
	primary, err := url.Parse(h.ApprovalPrimaryURL)
	return err == nil && primary.Scheme == "https" && primary.Host != "" && primary.User == nil && strings.EqualFold(r.Header.Get("Origin"), "https://"+primary.Host)
}
