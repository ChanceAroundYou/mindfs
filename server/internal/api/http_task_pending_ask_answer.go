package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// handleTaskPendingAskAnswer 处理 POST /api/tasks/{id}/pending-asks/{askId}/answer：
// 任务详情里所有「等用户回话」的统一回答入口（docs/plans/2026-12-19-router-led-lifecycle.md
// 第十章 10.5）。审批用 approve/reject（note 只对批准有意义），提问用 answer +
// q_i -> 文本。actor 门禁与旧 human-gate 一致：caller token（工具面/agent）一律 403，
// 浏览器用户与本地 CLI 可以回答；会话内审批仍走原有入口，不受影响。
//
// 关系校验：task 属于 root、ask 属于 task；缺失一律 404，不泄露存在性。
// 生命周期：提问先 CAS 领取再投递到来源路径（Router 卡 / 会话 tool call），
// 审批先 CAS 决定再镜像账本并按既有执行保护领取执行权，防双执行。
func (h *HTTPHandler) handleTaskPendingAskAnswer(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	askID := strings.TrimSpace(chi.URLParam(r, "askId"))
	if taskID == "" || askID == "" {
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
	// caller token 是工具面/agent 身份：待办只能由人回答。
	if strings.TrimSpace(r.Header.Get(callerTokenHeaderName)) != "" {
		respondError(w, http.StatusForbidden, errInvalidRequest("caller token cannot answer pending asks"))
		return
	}
	userID := h.approvalUserID()

	taskStore, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	task, err := taskStore.GetTask(r.Context(), taskID)
	if err != nil || task.RootID != rootID {
		respondError(w, http.StatusNotFound, errors.New("task not found in root"))
		return
	}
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
	if ask.TaskID != taskID || (ask.RootID != "" && ask.RootID != rootID) {
		respondError(w, http.StatusNotFound, errors.New("pending ask does not belong to this task"))
		return
	}
	if ask.UserID != "" && ask.UserID != userID {
		// 别人的待办对这个用户不存在；不泄露存在性。
		respondError(w, http.StatusNotFound, errors.New("pending ask not found"))
		return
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
func (h *HTTPHandler) answerPendingAskQuestion(
	w http.ResponseWriter, r *http.Request, svc *kanban.Service, store *kanban.PendingAskStore,
	task kanban.Task, ask kanban.PendingAsk, rootID, action string, req pendingAskAnswerRequest,
) {
	if action != "answer" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("question asks only accept action=answer"))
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
	activities, activityErr := svc.ActivityServiceForRoot(rootID)

	var deliverErr error
	switch ask.Source {
	case kanban.PendingAskSourceRouter:
		// Router 提问的送达 = 在提问卡上落一条用户留言（Router 读留言并继续）。
		// 活动路径内部对自己的账本确认是幂等的：这里已先领取，内部确认会落空，
		// 真正的确认由下面的 AcknowledgeAnswerDelivered 完成。
		if activityErr != nil {
			deliverErr = activityErr
		} else {
			_, _, deliverErr = activities.AnswerQuestionCardWithSource(
				r.Context(), task.ID, ask.ToolCallID, req.Answers, kanban.QuestionAnswerSourceUser)
		}
	default:
		// Node/Session 提问送达回会话里等待的 tool call；顺带把任务对话里的卡收掉。
		deliverErr = svc.DeliverNodeQuestionAnswer(r.Context(), rootID, ask.SessionKey, ask.ToolCallID, req.Answers)
		if deliverErr == nil && activityErr == nil {
			if _, _, markErr := activities.MarkTaskQuestionAnswered(r.Context(), ask.SessionKey, ask.ToolCallID, req.Answers); markErr != nil {
				log.Printf("[pending-ask] mark task question answered %s: %v", ask.ID, markErr)
			}
		}
	}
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

// answerPendingAskApproval 走审批生命周期：先 CAS 决定 ask（统一端点以 ask 为锚点，
// 与 handleApprovalDecide 同序），再镜像 agentgw 账本；账本存在且 pending 时按既有
// 执行保护领取执行权，账本缺失（仅 ask 的旧形态）只决定 ask。执行权 CAS 防双执行。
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
	updated, err := lifecycle.DecideTaskApproval(r.Context(), ask.ID, kanban.PendingAskDecisionInput{
		Decision:    decision,
		ActorRole:   kanban.PendingAskActorUser,
		ActorUserID: userID,
		Note:        note,
	})
	if err != nil {
		respondPendingAskAnswerError(w, err)
		return
	}
	if h.Approvals != nil {
		ledger, lerr := h.Approvals.Get(r.Context(), userID, ask.ID)
		if lerr == nil && ledger.Status == agentgw.ApprovalPending {
			decided, derr := h.Approvals.Decide(r.Context(), userID, ask.ID, approve, note, "pending_ask")
			if derr != nil {
				if !errors.Is(derr, agentgw.ErrApprovalAlreadyDecided) {
					respondApprovalError(w, derr)
					return
				}
				// 账本已被其它入口决定：执行归那个入口，这里不镜像执行。
				respondFinalPendingAsk(w, r, store, ask.ID, updated)
				return
			}
			h.notifyApprovalSettled(decided)
			if approve {
				claimed, cerr := lifecycle.ClaimTaskApprovalExecution(r.Context(), ask.ID, userID, "pending_ask_answer", "")
				if cerr != nil {
					respondPendingAskAnswerError(w, cerr)
					return
				}
				executed, execErr := h.Approvals.ExecuteApproved(r.Context(), userID, ask.ID)
				h.syncPendingAskApprovalExecutionResult(context.WithoutCancel(r.Context()), lifecycle, ask.ID, claimed.ExecutionClaimToken, executed, execErr)
				h.notifyApprovalSettled(executed)
			}
		}
	}
	respondFinalPendingAsk(w, r, store, ask.ID, updated)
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

// answerRouterQuestionCardViaPendingAsk 把旧活动入口（POST /api/tasks/{id}/activities/
// {activityId}/answer）的作答接进统一 pending_asks 生命周期。
//
// 为什么必须在这里领取：旧入口过去直接调 AnswerQuestionCardWithSource，而那条路径
// 先写用户留言、后确认 ask。提问卡的状态检查是读后写，两个作答者并发时都可能通过，
// 于是留下两条用户留言、Router 把同一件事做两遍（计划 10.6：并发作答只有一个生效）。
// 先 CAS 领取再投递，旧入口与统一端点就共用同一次领取。
//
// 返回 false 表示这张卡没有可用的统一记录，调用方按原有规则直接作答：
// 账本不可用、卡不是提问、答案对不上题目（旧客户端的自由格式），或作答者不是
// 网页用户（Router / controller 的作答由各自的工具路径领取）。
func (h *HTTPHandler) answerRouterQuestionCardViaPendingAsk(
	w http.ResponseWriter, r *http.Request, svc *kanban.Service, activities *kanban.ActivityService,
	taskID, activityID, rootID string, answers map[string]string, answeredBy string,
) bool {
	if answeredBy != "" && answeredBy != kanban.QuestionAnswerSourceUser {
		return false
	}
	store, err := svc.PendingAskStoreForRoot(rootID)
	if err != nil {
		return false
	}
	ask, err := store.GetPendingAsk(r.Context(), kanban.RouterQuestionPendingAskID(activityID))
	if err != nil || ask.Kind != kanban.PendingAskKindQuestion {
		return false
	}
	live, err := kanban.PendingAskAnswerFromLiveAnswers(ask, answers)
	if err != nil {
		return false
	}
	claimToken, err := newPendingAskClaimToken()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return true
	}
	claimed, err := store.ClaimQuestionAnswer(r.Context(), ask.ID, kanban.PendingAskAnswerClaim{
		Answers: live, AnsweredBy: kanban.PendingAskActorUser, ClaimToken: claimToken,
	})
	if err != nil {
		respondPendingAskAnswerError(w, err)
		return true
	}
	userAct, agentAct, deliverErr := activities.AnswerQuestionCardWithSource(
		r.Context(), taskID, activityID, answers, kanban.QuestionAnswerSourceUser)
	if deliverErr != nil {
		releasePendingAskAnswerClaim(store, ask.ID, claimToken)
		respondQuestionAnswerError(w, deliverErr)
		return true
	}
	if _, err := store.AcknowledgeAnswerDelivered(r.Context(), ask.ID, kanban.PendingAskDeliveryAck{
		ClaimToken: claimToken, SessionKey: claimed.SessionKey, ToolCallID: claimed.ToolCallID,
	}); err != nil {
		// 留言已经落成，Router 能读到答案；只是 ask 还停在 answering，不能让用户重发。
		log.Printf("[pending-ask] acknowledge activity answer delivered %s: %v", ask.ID, err)
	}
	respondJSON(w, http.StatusOK, map[string]any{"user_activity": userAct, "agent_activity": agentAct})
	return true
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
	if ask.ToolCallID != "" {
		out["tool_call_id"] = ask.ToolCallID
	}
	return out
}