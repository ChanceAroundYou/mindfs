package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// handleTaskPendingAskAnswer 处理 POST /api/tasks/{id}/pending-asks/{askId}/answer：
// 任务详情里所有「等用户回话」的统一回答入口（docs/plans/2026-12-19-router-led-lifecycle.md
// 第十章 10.5）。审批用 approve/reject（note 只对批准有意义），提问用 answer + q_i -> 文本。
//
// 关系校验：task 属于 root、ask 属于 task；缺失一律 404，不泄露存在性。
// 生命周期：提问先 CAS 领取再投递到来源路径（Router 卡 / 会话 tool call），
// 审批先 CAS 决定再镜像账本并按既有执行保护领取执行权，防双执行。
func (h *HTTPHandler) handleTaskPendingAskAnswer(w http.ResponseWriter, r *http.Request) {
	h.handlePendingAnswer(w, r, false)
}
func (h *HTTPHandler) handleGlobalPendingAnswer(w http.ResponseWriter, r *http.Request) {
	h.handlePendingAnswer(w, r, true)
}
func (h *HTTPHandler) handleGlobalPendingAsks(w http.ResponseWriter, r *http.Request) {
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		respondError(w, 503, errors.New("pending asks unavailable"))
		return
	}
	rows, err := lifecycle.UserPendingAsks(r.Context(), h.approvalUserID())
	if err != nil {
		respondPendingAskAnswerError(w, err)
		return
	}
	respondJSON(w, 200, map[string]any{"pending_asks": rows})
}
func (h *HTTPHandler) handlePendingAnswer(w http.ResponseWriter, r *http.Request, global bool) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	askID := strings.TrimSpace(chi.URLParam(r, "askId"))
	if !global && taskID == "" || askID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("task id and ask id required"))
		return
	}
	var req pendingAskAnswerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid JSON body"))
		return
	}
	rootID := strings.TrimSpace(req.RootID)
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "approve", "reject", "answer":
	default:
		respondError(w, http.StatusBadRequest, errInvalidRequest("action must be approve, reject or answer"))
		return
	}
	userID := h.approvalUserID()

	store, err := svc.PendingAskStoreForRoot(rootID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	ask, err := store.GetPendingAsk(r.Context(), askID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	if (!global && ask.TaskID != taskID) || (ask.RootID != "" && ask.RootID != rootID) {
		respondError(w, http.StatusNotFound, errors.New("pending ask does not belong to this task"))
		return
	}
	if ask.UserID != "" && ask.UserID != userID {
		// 别人的待办对这个用户不存在；不泄露存在性。
		respondError(w, http.StatusNotFound, errors.New("pending ask not found"))
		return
	}

	if (global || ask.Source == kanban.PendingAskSourceActionGate) && (!ownedAction(ask, userID) || ask.RootID != rootID) {
		respondError(w, 404, errors.New("pending ask not found"))
		return
	}
	var task kanban.Task
	if isProjectApproval(ask.ActionKind) {
		if !ownedAction(ask, userID) || ask.TaskID == "" || ask.RootID != rootID {
			respondError(w, http.StatusNotFound, kanban.ErrPendingAskNotFound)
			return
		}
		taskID = ask.TaskID
	}
	if !global || isProjectApproval(ask.ActionKind) {
		taskStore, err := svc.TaskStoreForRoot(rootID)
		if err != nil {
			respondError(w, http.StatusNotFound, err)
			return
		}
		task, err = taskStore.GetTask(r.Context(), taskID)
		if err != nil || task.RootID != rootID {
			respondError(w, http.StatusNotFound, errors.New("task not found in root"))
			return
		}
	}
	switch ask.Kind {
	case kanban.PendingAskKindQuestion:
		h.answerPendingAskQuestion(w, r, svc, store, task, ask, rootID, action, req)
	case kanban.PendingAskKindApproval:
		h.answerPendingAskApproval(w, r, store, ask, action, req, userID)
	default:
		respondError(w, http.StatusBadRequest, errInvalidRequest("unsupported pending ask kind"))
	}
}

type pendingAskAnswerRequest struct {
	RootID  string            `json:"root_id"`
	Action  string            `json:"action"`
	Answers map[string]string `json:"answers"`
	Note    string            `json:"note"`
}

// answerPendingAskQuestion 走提问生命周期：答案归一 → CAS 领取 → 投递到来源路径 →
// 确认送达。投递失败释放领取，让用户能重试。
//
// Router 提问整体委托给 kanban：领取、回答落成下一条用户留言（message_queue）
// 与确认在 AnswerRouterQuestionAsk 内一次完成，这里不再自行领取/确认。
func (h *HTTPHandler) answerPendingAskQuestion(
	w http.ResponseWriter, r *http.Request, svc *kanban.Service, store *kanban.PendingAskStore,
	task kanban.Task, ask kanban.PendingAsk, rootID, action string, req pendingAskAnswerRequest,
) {
	if action != "answer" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("question asks only accept action=answer"))
		return
	}
	if ask.Source == kanban.PendingAskSourceRouter {
		activities, activityErr := svc.ActivityServiceForRoot(rootID)
		if activityErr != nil {
			respondPendingAskDeliveryError(w, activityErr)
			return
		}
		updated, err := activities.AnswerRouterQuestionAsk(r.Context(), task, ask, req.Answers, kanban.QuestionAnswerSourceUser)
		if err != nil {
			respondPendingAskAnswerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"ask": projectPendingAskAnswer(updated)})
		return
	}
	live, err := kanban.PendingAskAnswerFromLiveAnswers(ask, req.Answers)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	claimToken, err := newPendingAskClaimToken()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	claimed, err := store.ClaimQuestionAnswer(r.Context(), ask.ID, kanban.PendingAskAnswerClaim{
		Answers: live, AnsweredBy: kanban.PendingAskActorUser, ClaimToken: claimToken,
	})
	if err != nil {
		respondPendingAskAnswerError(w, err)
		return
	}
	// Node/Session 提问送达回会话里等待的 tool call；待办真值是 pending_asks，
	// 领取与确认由本处理器完成，不再有任务对话卡需要收口。
	deliverErr := svc.DeliverNodeQuestionAnswer(r.Context(), rootID, ask.SessionKey, ask.ToolCallID, req.Answers)
	if deliverErr != nil {
		releasePendingAskAnswerClaim(store, ask.ID, claimToken)
		respondPendingAskDeliveryError(w, deliverErr)
		return
	}
	updated, err := store.AcknowledgeAnswerDelivered(r.Context(), ask.ID, kanban.PendingAskDeliveryAck{
		ClaimToken: claimToken, SessionKey: claimed.SessionKey, ToolCallID: claimed.ToolCallID,
	})
	if err != nil {
		// 已送达但确认失败：记日志并按已领取状态返回；卡片不再是 pending，用户无法重发。
		log.Printf("[pending-ask] acknowledge answer delivered %s: %v", ask.ID, err)
		updated = claimed
	}
	respondJSON(w, http.StatusOK, map[string]any{"ask": projectPendingAskAnswer(updated)})
}

// PendingAsk is the sole decision and execution authority.
func (h *HTTPHandler) answerPendingAskApproval(
	w http.ResponseWriter, r *http.Request, store *kanban.PendingAskStore,
	ask kanban.PendingAsk, action string, req pendingAskAnswerRequest, userID string,
) {
	if action == "answer" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("approval asks only accept action=approve or reject"))
		return
	}
	approve := action == "approve"
	note := strings.TrimSpace(req.Note)
	if !approve {
		// 附言只对批准有意义；store 也拒绝把 note 写进 reject。
		note = ""
	}
	// kanban 原生审批（workflow 发布固化 / human gate）不走 agentgw 账本：决定与
	// 执行由 kanban 服务一次完成（CAS 决定 → 领取执行权 → 执行 → 留痕），补上
	// 「账本缺失 = 只决定不执行」的缺口。账本路径保持原样。
	switch {
	case ask.ActionKind == kanban.PendingAskActionWorkflowPublish:
		h.answerWorkflowPublishApproval(w, r, store, ask, req, approve, note, userID)
		return
	case ask.Source == kanban.PendingAskSourceWorkflowGate:
		h.answerWorkflowGateApproval(w, r, store, ask, req, approve, note, userID)
		return
	}
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
		return
	}
	decision := kanban.PendingAskDecisionReject
	if approve {
		decision = kanban.PendingAskDecisionApprove
	}
	var (
		updated kanban.PendingAsk
		err     error
	)
	if approve && sameUserApprovedDecision(ask, userID, note) {
		// The previous request may have persisted approval and exited before
		// claiming execution. Reuse only this exact user's recorded decision.
		updated = ask
	} else {
		updated, err = lifecycle.DecideTaskApproval(r.Context(), ask.ID, kanban.PendingAskDecisionInput{
			Decision:    decision,
			ActorRole:   kanban.PendingAskActorUser,
			ActorUserID: userID,
			Note:        note,
		})
		if err != nil && approve {
			// Two identical retries can race. If another request won the decision
			// CAS, permit this one to proceed only when that exact approval row is
			// now recorded. ClaimApprovalExecution still permits a single runner.
			if current, reloadErr := store.GetPendingAsk(r.Context(), ask.ID); reloadErr == nil && sameUserApprovedDecision(current, userID, note) {
				updated, err = current, nil
			}
		}
		if err != nil {
			respondPendingAskAnswerError(w, err)
			return
		}
	}
	defer h.AppContext.PendingApprovalChanged(context.WithoutCancel(r.Context()), updated)
	if approve {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
		defer cancel()
		updated, err = h.executePendingAction(ctx, lifecycle, ask, userID)
		if err != nil {
			respondPendingAskAnswerError(w, err)
			return
		}
	}
	respondFinalPendingAsk(w, r, store, ask.ID, updated)
}

func sameUserApprovedDecision(ask kanban.PendingAsk, userID, note string) bool {
	return isProjectApproval(ask.ActionKind) && ask.UserID == userID &&
		ask.Status == kanban.PendingAskStatusApproved &&
		ask.DecidedBy == kanban.PendingAskActorUser &&
		strings.TrimSpace(userID) != "" && ask.DecidedUserID == userID &&
		ask.DecisionNote == note
}

// answerWorkflowPublishApproval 把「固化进目录」审批路由到 kanban 服务：CAS
// 决定 → 领取执行权 → 按卡片快照写目录 → 执行留痕。快照过期按执行失败留痕并
// 返回 409；重复决定/越权被 CAS 拒绝。拒绝分支什么都不写目录。
func (h *HTTPHandler) answerWorkflowPublishApproval(
	w http.ResponseWriter, r *http.Request, store *kanban.PendingAskStore,
	ask kanban.PendingAsk, req pendingAskAnswerRequest, approve bool, note, userID string,
) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	final, err := svc.AnswerWorkflowPublishApproval(r.Context(), req.RootID, ask.TaskID, ask.ID, approve, note, userID)
	if err != nil {
		respondPendingAskAnswerError(w, err)
		return
	}
	respondFinalPendingAsk(w, r, store, ask.ID, final)
}

// answerWorkflowGateApproval 把 human gate 审批路由到 kanban 服务：权威决议在
// gate 节点的 CAS（ResolveWorkflowHumanGateAs），待办由决议路径按同一决定收口。
// gate 已在别处决议时本待办作废并返回 409 —— 这次回答没有生效。
func (h *HTTPHandler) answerWorkflowGateApproval(
	w http.ResponseWriter, r *http.Request, store *kanban.PendingAskStore,
	ask kanban.PendingAsk, req pendingAskAnswerRequest, approve bool, note, userID string,
) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	final, err := svc.AnswerWorkflowHumanGateApproval(r.Context(), req.RootID, ask.TaskID, ask.ID, approve, note, userID)
	if err != nil {
		respondPendingAskAnswerError(w, err)
		return
	}
	respondFinalPendingAsk(w, r, store, ask.ID, final)
}

func respondFinalPendingAsk(w http.ResponseWriter, r *http.Request, store *kanban.PendingAskStore, id string, fallback kanban.PendingAsk) {
	final, err := store.GetPendingAsk(r.Context(), id)
	if err != nil {
		final = fallback
	}
	respondJSON(w, http.StatusOK, map[string]any{"ask": projectPendingAskAnswer(final)})
}

func releasePendingAskAnswerClaim(store *kanban.PendingAskStore, id, claimToken string) {
	if _, err := store.ReleaseQuestionAnswerClaim(context.Background(), id, claimToken); err != nil {
		log.Printf("[pending-ask] release answer claim %s: %v", id, err)
	}
}

// respondPendingAskAnswerError 把统一回答端点的失败映射成状态码：
// 领取/决定冲突与过期 → 409，越权 → 403，缺失 → 404。workflow 发布快照过期与
// gate 的「已在别处决议 / 不再可操作」也按冲突 409 返回。
func respondPendingAskAnswerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errProjectResumeUnavailable):
		respondApprovalCode(w, http.StatusServiceUnavailable, "project_action_resume_unavailable")
	case errors.Is(err, errProjectApprovalMismatch):
		respondApprovalCode(w, http.StatusConflict, "project_action_approval_mismatch")
	case errors.Is(err, kanban.ErrPendingAskNotOpen),
		errors.Is(err, kanban.ErrPendingAskAlreadyClaimed),
		errors.Is(err, kanban.ErrPendingAskClaimMismatch),
		errors.Is(err, kanban.ErrPendingAskDecisionConflict),
		errors.Is(err, kanban.ErrPendingAskExecutionUnknown),
		errors.Is(err, agentgw.ErrApprovalAlreadyDecided),
		errors.Is(err, agentgw.ErrApprovalDecisionConflict),
		errors.Is(err, agentgw.ErrPreconditionFailed),
		errors.Is(err, kanban.ErrWorkflowPublishStale),
		errors.Is(err, kanban.ErrWorkflowHumanGateAlreadyDecided),
		errors.Is(err, kanban.ErrWorkflowHumanGateNotWaiting),
		errors.Is(err, kanban.ErrRunflowNodeNotActionable):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrPendingAskUnauthorized):
		respondError(w, http.StatusForbidden, err)
	case errors.Is(err, kanban.ErrPendingAskNotFound), errors.Is(err, agentgw.ErrApprovalNotFound):
		respondError(w, http.StatusNotFound, err)
	case errors.Is(err, kanban.ErrPendingAskExpired), errors.Is(err, agentgw.ErrApprovalExpired):
		respondError(w, http.StatusGone, err)
	default:
		respondApprovalError(w, err)
	}
}

// respondPendingAskDeliveryError 映射投递失败：目标已答/已消失 → 409（ask 过期），
// 答案不合规 → 400，其余（投递端口未装配/会话不可达）→ 502，领取已释放可重试。
func respondPendingAskDeliveryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kanban.ErrQuestionAlreadyAnswered), errors.Is(err, kanban.ErrActivityNotFound):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrQuestionSessionBound),
		errors.Is(err, kanban.ErrQuestionAnswerRequired),
		errors.Is(err, kanban.ErrQuestionAnswerSourceUnknown):
		respondError(w, http.StatusBadRequest, err)
	default:
		respondError(w, http.StatusBadGateway, err)
	}
}

// projectPendingAskAnswer 是统一端点返回的 ask 形状：与任务详情的 pending_asks
// 投影同族，另带 status/session_key/tool_call_id 供前端核对；不含执行参数、
// 领取凭据或内部答复。
func projectPendingAskAnswer(ask kanban.PendingAsk) map[string]any {
	out := map[string]any{
		"id":             ask.ID,
		"task_id":        ask.TaskID,
		"root_id":        ask.RootID,
		"source":         ask.Source,
		"kind":           ask.Kind,
		"status":         ask.Status,
		"action_summary": ask.ActionSummary,
		"created_at":     ask.CreatedAt,
		"updated_at":     ask.UpdatedAt,
	}
	if len(ask.Questions) > 0 {
		out["questions"] = ask.Questions
	}
	if ask.SessionKey != "" {
		out["session_key"] = ask.SessionKey
	}
	if ask.ExecutionError != "" {
		out["execution_error"] = ask.ExecutionError
	}
	if ask.ToolCallID != "" {
		out["tool_call_id"] = ask.ToolCallID
	}
	return out
}
