package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mindfs/server/internal/agentgw"
)

// approvalWaitMaxSlice 是长轮询单片上限；与 /api/sessions/.../wait 一致
// （relay 30s 头超时下留余量）。CLI 的 --timeout 是跨片总预算，不在这里实现。
const approvalWaitMaxSlice = 20 * time.Second

// approvalWaitSlice 把请求的 timeout 夹紧到单次 HTTP 响应能等待的时长。
func approvalWaitSlice(requested time.Duration) time.Duration {
	if requested <= 0 {
		return approvalWaitMaxSlice
	}
	if requested > approvalWaitMaxSlice {
		return approvalWaitMaxSlice
	}
	return requested
}

// handleLocalAgentApprovals 是本地 CLI 网关的审批面。全部先过 localAgentCaller
// （回环 + 主机 + CLI 令牌）。decide 不在此暴露 —— 决定权只在浏览器。
func (h *HTTPHandler) handleLocalAgentApprovals(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.localAgentCaller(w, r); !ok {
		return
	}
	if h.Approvals == nil {
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
		return
	}
	const marker = "/local/api/agent/approvals"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.Trim(rest, "/")

	userID := h.approvalUserID()
	if rest == "" {
		if r.Method != http.MethodGet {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		h.localAgentApprovalsList(w, r, userID)
		return
	}

	parts := strings.Split(rest, "/")
	id := strings.TrimSpace(parts[0])
	action := ""
	if len(parts) > 1 {
		action = strings.TrimSpace(parts[1])
	}
	if id == "" {
		respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
		return
	}

	switch action {
	case "":
		if r.Method != http.MethodGet {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		a, err := h.Approvals.Get(r.Context(), userID, id)
		if err != nil {
			respondApprovalError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, a)
	case "wait":
		if r.Method != http.MethodGet {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		h.localAgentApprovalsWait(w, r, userID, id)
	case "cancel":
		if r.Method != http.MethodPost {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		if err := h.syncPendingAskApprovalCancel(r.Context(), userID, id); err != nil {
			respondPendingAskApprovalError(w, err)
			return
		}
		a, err := h.Approvals.Cancel(r.Context(), userID, id)
		if err != nil {
			respondApprovalError(w, err)
			return
		}
		h.notifyApprovalSettled(a)
		respondJSON(w, http.StatusOK, map[string]any{"approval": a})
	default:
		// decide 及任何未知子路径一律 404 route_not_found：工具面不暴露决定权。
		respondJSON(w, http.StatusNotFound, map[string]any{
			"error": "route_not_found",
			"code":  "route_not_found",
		})
	}
}

func (h *HTTPHandler) localAgentApprovalsList(w http.ResponseWriter, r *http.Request, userID string) {
	opts := agentgw.ApprovalListOptions{
		UserID: userID,
		RootID: strings.TrimSpace(r.URL.Query().Get("root")),
		Status: agentgw.ApprovalStatus(strings.TrimSpace(r.URL.Query().Get("status"))),
		After:  strings.TrimSpace(r.URL.Query().Get("after")),
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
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

func (h *HTTPHandler) localAgentApprovalsWait(w http.ResponseWriter, r *http.Request, userID, id string) {
	var requested time.Duration
	if raw := strings.TrimSpace(r.URL.Query().Get("timeout")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
			return
		}
		requested = d
	}
	ctx, cancel := context.WithTimeout(r.Context(), approvalWaitSlice(requested))
	defer cancel()
	row, err := h.Approvals.Wait(ctx, userID, id)
	timedOut := errors.Is(err, agentgw.ErrApprovalWaitTimeout)
	if err != nil && !timedOut {
		respondApprovalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"approval": row, "timed_out": timedOut})
}
