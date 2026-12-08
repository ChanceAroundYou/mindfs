package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
)

// handleApprovalsList 返回本账户审批卡的增量列表（浏览器侧，只读）。
func (h *HTTPHandler) handleApprovalsList(w http.ResponseWriter, r *http.Request) {
	if h.Approvals == nil {
		respondError(w, http.StatusNotImplemented, agentgw.ErrApprovalStoreNotReady)
		return
	}
	opts := agentgw.ApprovalListOptions{
		UserID: h.approvalUserID(),
		RootID: strings.TrimSpace(r.URL.Query().Get("root")),
		Status: agentgw.ApprovalStatus(strings.TrimSpace(r.URL.Query().Get("status"))),
		After:  strings.TrimSpace(r.URL.Query().Get("after")),
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, http.StatusBadRequest, errInvalidRequest("invalid limit"))
			return
		}
		opts.Limit = n
	}
	rows, err := h.Approvals.List(r.Context(), opts)
	if err != nil {
		respondApprovalError(w, err)
		return
	}
	if rows == nil {
		rows = []agentgw.Approval{}
	}
	respondJSON(w, http.StatusOK, map[string]any{"approvals": rows})
}

// handleApprovalDetail 返回单卡（浏览器侧，只读）。
func (h *HTTPHandler) handleApprovalDetail(w http.ResponseWriter, r *http.Request) {
	if h.Approvals == nil {
		respondError(w, http.StatusNotImplemented, agentgw.ErrApprovalStoreNotReady)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("missing approval id"))
		return
	}
	a, err := h.Approvals.Get(r.Context(), h.approvalUserID(), id)
	if err != nil {
		respondApprovalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, a)
}

// handleApprovalDecide 是决定入口：只接受同源浏览器。决定权来自「有浏览器页面」，
// 不来自身份 —— 工具面（agent 网关 / 本地 CLI 令牌）一律 403，防止 agent 自我批准。
// approve 成功后立即执行动作；CAS 冲突等执行失败也返回 200（行内 status=failed）。
func (h *HTTPHandler) handleApprovalDecide(w http.ResponseWriter, r *http.Request) {
	if h.browserToolSurfaceDenied(w, r) {
		return
	}
	if !transferBrowserOriginAllowed(r) {
		writeApprovalForbidden(w)
		return
	}
	if h.Approvals == nil {
		respondError(w, http.StatusNotImplemented, agentgw.ErrApprovalStoreNotReady)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("missing approval id"))
		return
	}
	var body struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid body"))
		return
	}
	decision := strings.ToLower(strings.TrimSpace(body.Decision))
	if decision != "approve" && decision != "reject" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("decision must be approve or reject"))
		return
	}
	approve := decision == "approve"
	userID := h.approvalUserID()

	decided, err := h.Approvals.Decide(r.Context(), userID, id, approve, body.Note, "browser")
	if err != nil {
		respondApprovalError(w, err)
		return
	}
	if approve {
		executed, execErr := h.Approvals.ExecuteApproved(r.Context(), userID, id)
		h.notifyApprovalSettled(executed)
		// CAS 冲突（前置条件不再满足）在 200 里显式报错，卡本身已落 failed。
		if errors.Is(execErr, agentgw.ErrPreconditionFailed) {
			respondJSON(w, http.StatusOK, map[string]any{
				"error":    "precondition_failed",
				"code":     "precondition_failed",
				"detail":   executed.ExecutionError,
				"approval": executed,
			})
			return
		}
		// 目标节点错误不升级为 HTTP 错误：行内已是 failed，execution 带 HTTP 状态。
		respondJSON(w, http.StatusOK, map[string]any{
			"approval":  executed,
			"execution": map[string]any{"status": executed.ExecutionStatus},
		})
		return
	}
	h.notifyApprovalSettled(decided)
	respondJSON(w, http.StatusOK, map[string]any{"approval": decided})
}

// browserToolSurfaceDenied 是 decide 的工具面门禁（§3.2）：带 agent / 本地 CLI 令牌
// 视为工具面调用，拒绝并写 403。返回 true 表示已写响应。
func (h *HTTPHandler) browserToolSurfaceDenied(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get(callerTokenHeaderName)) != "" ||
		strings.TrimSpace(r.Header.Get(localCLIHeaderName)) != "" {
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

// approvalUserID 返回账本所属账户：优先取运行期账户，回落到 store 绑定值。
func (h *HTTPHandler) approvalUserID() string {
	if h.AppContext != nil {
		if uid := strings.TrimSpace(h.AppContext.RuntimeUserID()); uid != "" {
			return uid
		}
	}
	if h.Approvals != nil {
		return h.Approvals.UserID()
	}
	return ""
}

func (h *HTTPHandler) notifyApprovalSettled(a agentgw.Approval) {
	if h.AppContext != nil {
		_ = h.AppContext.notifyApprovalSettled(context.Background(), a)
	}
}

func respondApprovalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agentgw.ErrApprovalStoreNotReady):
		respondError(w, http.StatusNotImplemented, err)
	case errors.Is(err, agentgw.ErrApprovalNotFound):
		respondError(w, http.StatusNotFound, err)
	case errors.Is(err, agentgw.ErrApprovalAlreadyDecided):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, agentgw.ErrApprovalExpired):
		respondError(w, http.StatusGone, err)
	case errors.Is(err, agentgw.ErrPreconditionFailed):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, agentgw.ErrUnsupportedActionKind):
		respondError(w, http.StatusUnprocessableEntity, err)
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}