package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// handleApprovalsList 返回本账户审批卡的增量列表（浏览器侧，只读）。
func (h *HTTPHandler) handleApprovalsList(w http.ResponseWriter, r *http.Request) {
	if h.Approvals == nil {
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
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

// handleApprovalDetail 返回单卡（浏览器侧，只读）。
func (h *HTTPHandler) handleApprovalDetail(w http.ResponseWriter, r *http.Request) {
	if h.Approvals == nil {
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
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
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
		return
	}
	var body struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
		return
	}
	decision := strings.ToLower(strings.TrimSpace(body.Decision))
	if decision != "approve" && decision != "reject" {
		respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
		return
	}
	approve := decision == "approve"
	userID := h.approvalUserID()
	if err := h.syncPendingAskApprovalDecision(r.Context(), userID, id, approve, body.Note); err != nil {
		respondPendingAskApprovalError(w, err)
		return
	}

	decided, err := h.Approvals.Decide(r.Context(), userID, id, approve, body.Note, "browser")
	if err != nil {
		respondApprovalError(w, err)
		return
	}
	if approve {
		lifecycle := h.pendingAskApprovalLifecycle()
		claimToken := ""
		if lifecycle != nil {
			claimed, claimErr := lifecycle.ClaimTaskApprovalExecution(
				r.Context(), id, userID, "approval_decide", "")
			if claimErr != nil {
				respondPendingAskApprovalError(w, claimErr)
				return
			}
			claimToken = claimed.ExecutionClaimToken
		}
		executed, execErr := h.Approvals.ExecuteApproved(r.Context(), userID, id)
		if lifecycle != nil && claimToken != "" {
			h.syncPendingAskApprovalExecutionResult(
				context.WithoutCancel(r.Context()), lifecycle, id, claimToken, executed, execErr)
		}
		h.notifyApprovalSettled(executed)
		if errors.Is(execErr, agentgw.ErrApprovalExecutionUnknown) {
			respondApprovalError(w, execErr)
			return
		}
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

// pendingAskApprovalLifecycle 在 Kanban 与 pending_asks 都可用时返回生命周期适配器；
// 老装配（无 Kanban）保持仅 legacy 账本行为。
func (h *HTTPHandler) pendingAskApprovalLifecycle() *kanban.PendingAskApprovalLifecycle {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil
	}
	return kanban.NewPendingAskApprovalLifecycle(h.AppContext.Kanban, h.approvalUserID)
}

// syncPendingAskApprovalDecision 在 legacy 决定与执行之前同步审批决定到 pending_asks。
// legacy 仍 pending 时 pending ask 必须存在且状态合法；缺失/已领取/未知一律 fail-closed，
// 不允许绕过统一待办直接落到 legacy 执行。
func (h *HTTPHandler) syncPendingAskApprovalDecision(ctx context.Context, userID, id string, approve bool, note string) error {
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		return nil
	}
	current, err := h.Approvals.Get(ctx, userID, id)
	if err != nil || current.Status != agentgw.ApprovalPending {
		return nil
	}
	ask, err := lifecycle.GetTaskApproval(ctx, id)
	if err != nil {
		return err
	}
	if ask.UserID != "" && ask.UserID != userID {
		return kanban.ErrPendingAskUnauthorized
	}
	switch ask.Status {
	case kanban.PendingAskStatusPending:
	case kanban.PendingAskStatusApproved:
		if approve {
			return nil
		}
		return kanban.ErrPendingAskNotOpen
	case kanban.PendingAskStatusExecuting:
		return kanban.ErrPendingAskAlreadyClaimed
	case kanban.PendingAskStatusExecutionUnknown:
		return kanban.ErrPendingAskExecutionUnknown
	default:
		return kanban.ErrPendingAskNotOpen
	}
	decision := kanban.PendingAskDecisionReject
	if approve {
		decision = kanban.PendingAskDecisionApprove
	}
	_, err = lifecycle.DecideTaskApproval(ctx, id, kanban.PendingAskDecisionInput{
		Decision:    decision,
		ActorRole:   kanban.PendingAskActorUser,
		ActorUserID: userID,
		Note:        note,
	})
	return err
}

// syncPendingAskApprovalCancel 把 CLI 取消同步为 pending_asks 的 cancelled 终态。
func (h *HTTPHandler) syncPendingAskApprovalCancel(ctx context.Context, userID, id string) error {
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		return nil
	}
	current, err := h.Approvals.Get(ctx, userID, id)
	if err != nil || current.Status != agentgw.ApprovalPending {
		return nil
	}
	ask, err := lifecycle.GetTaskApproval(ctx, id)
	if err != nil {
		return err
	}
	if ask.UserID != "" && ask.UserID != userID {
		return kanban.ErrPendingAskUnauthorized
	}
	_, err = lifecycle.CancelTaskApprovalForUser(ctx, id, userID, "approval_cancelled")
	return err
}

// syncPendingAskApprovalExecutionResult 把 legacy 执行结果回填到 pending ask。
// 调用方使用无取消 context，避免客户端断连导致 pending 状态写回丢失。
func (h *HTTPHandler) syncPendingAskApprovalExecutionResult(
	ctx context.Context,
	lifecycle *kanban.PendingAskApprovalLifecycle,
	id, claimToken string,
	executed agentgw.Approval,
	execErr error,
) {
	if errors.Is(execErr, agentgw.ErrApprovalExecutionUnknown) {
		reason := executed.ExecutionError
		if reason == "" {
			reason = "approval_execution_unknown"
		}
		if _, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, id, kanban.PendingAskExecutionUnknownInput{
			ClaimToken: claimToken,
			Reason:     reason,
		}); err != nil {
			log.Printf("[approvals] pending_ask_unknown_sync.error id=%s err=%v", id, err)
		}
		return
	}
	switch executed.Status {
	case agentgw.ApprovalExecuted:
		if _, err := lifecycle.CompleteTaskApprovalExecution(ctx, id, kanban.PendingAskExecutionCompletion{
			ClaimToken: claimToken,
			Succeeded:  true,
			Result:     pendingApprovalResult(executed),
		}); err != nil {
			log.Printf("[approvals] pending_ask_complete_sync.error id=%s err=%v", id, err)
		}
	case agentgw.ApprovalFailed:
		message := executed.ExecutionError
		if message == "" {
			message = "approval execution failed"
		}
		if _, err := lifecycle.CompleteTaskApprovalExecution(ctx, id, kanban.PendingAskExecutionCompletion{
			ClaimToken: claimToken,
			Succeeded:  false,
			Result:     pendingApprovalResult(executed),
			Error:      message,
		}); err != nil {
			log.Printf("[approvals] pending_ask_failure_sync.error id=%s err=%v", id, err)
		}
	case agentgw.ApprovalPending, agentgw.ApprovalApproved, agentgw.ApprovalExecuting:
		if execErr == nil {
			return
		}
		if _, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, id, kanban.PendingAskExecutionUnknownInput{
			ClaimToken: claimToken,
			Reason:     execErr.Error(),
		}); err != nil {
			log.Printf("[approvals] pending_ask_unknown_sync.error id=%s err=%v", id, err)
		}
	default:
		if execErr != nil {
			if _, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, id, kanban.PendingAskExecutionUnknownInput{
				ClaimToken: claimToken,
				Reason:     execErr.Error(),
			}); err != nil {
				log.Printf("[approvals] pending_ask_unknown_sync.error id=%s err=%v", id, err)
			}
		}
	}
}

func pendingApprovalResult(approval agentgw.Approval) map[string]any {
	result := map[string]any{
		"ok":               approval.Status == agentgw.ApprovalExecuted,
		"approval_status":  string(approval.Status),
		"execution_status": approval.ExecutionStatus,
	}
	if approval.ExecutionError != "" {
		result["error"] = approval.ExecutionError
	}
	if approval.ExecutedAt != nil && !approval.ExecutedAt.IsZero() {
		result["executed_at"] = approval.ExecutedAt.UTC().Format(time.RFC3339Nano)
	}
	return result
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
