package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// 任务消息入口：/api/tasks/{id}/messages。真值是 message_queue 行；
// 新运行时不写也不读 task_activities（旧 /activities 运行时路由已删除）。

// handleTaskMessageCreate handles POST /api/tasks/{id}/messages.
//
// 请求体兼容旧 activities 字段：root_id / body / workflow_choice /
// workflow_version_id / agent / model / effort / fast_service / agent_mode，
// 另收 client_message_id 作为幂等稳定 ID。留言持久进 message_queue：
// 任务忙时保留排队，空闲时触发 Router 调度；同一稳定 ID 重复提交幂等
// 返回既有消息。响应 {"message": TaskMessage, "queued": bool} —— queued
// 表示本次调用新入队；幂等重复时为 false，message 为已存在的消息。
func (h *HTTPHandler) handleTaskMessageCreate(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if taskID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("task_id required"))
		return
	}
	var req struct {
		RootID            string  `json:"root_id"`
		Body              string  `json:"body"`
		WorkflowChoice    string  `json:"workflow_choice"`
		WorkflowVersionID *string `json:"workflow_version_id"`
		ClientMessageID   string  `json:"client_message_id"`
		Agent             string  `json:"agent"`
		Model             string  `json:"model"`
		Effort            string  `json:"effort"`
		FastService       string  `json:"fast_service"`
		AgentMode         string  `json:"agent_mode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxActivityRequestBytes)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	rootID := strings.TrimSpace(req.RootID)
	if rootID == "" {
		rootID = taskActivityRootID(r)
	}
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	activityService, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	msg, queued, err := activityService.PostTaskMessage(r.Context(), kanban.TaskMessageInput{
		RootID:            rootID,
		TaskID:            taskID,
		Body:              req.Body,
		ClientMessageID:   strings.TrimSpace(req.ClientMessageID),
		WorkflowChoice:    strings.TrimSpace(req.WorkflowChoice),
		WorkflowVersionID: req.WorkflowVersionID,
		Agent:             strings.TrimSpace(req.Agent),
		Model:             strings.TrimSpace(req.Model),
		Effort:            strings.TrimSpace(req.Effort),
		FastService:       strings.TrimSpace(req.FastService),
		AgentMode:         strings.TrimSpace(req.AgentMode),
	})
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"message": msg, "queued": queued})
}

// handleTaskMessagesList handles GET /api/tasks/{id}/messages?root_id=&state=.
// 返回未消费的任务留言：{"messages": [...]}。state 为空时返回全部未消费行
// （queued / pending_phase / needs_user / blocked / unknown）。
func (h *HTTPHandler) handleTaskMessagesList(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if taskID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("task_id required"))
		return
	}
	rootID := taskActivityRootID(r)
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	activityService, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	messages, err := activityService.TaskMessages(r.Context(), taskID, rootID, strings.TrimSpace(r.URL.Query().Get("state")))
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"messages": messages})
}

// handleTaskMessageCancel handles DELETE /api/tasks/{id}/messages/{messageId}.
// 取消一条未消费消息；已被消费或撤销时幂等返回 {"cancelled": false}。
func (h *HTTPHandler) handleTaskMessageCancel(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	messageID := strings.TrimSpace(chi.URLParam(r, "messageId"))
	if taskID == "" || messageID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("task_id and message_id required"))
		return
	}
	rootID := taskActivityRootID(r)
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	activityService, err := svc.ActivityServiceForRoot(rootID)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	cancelled, err := activityService.CancelTaskMessage(r.Context(), taskID, messageID, rootID)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled})
}

// respondTaskMessageError 把任务消息入口的错误映射成状态码：终态任务拒收
// 与幂等冲突是 409，消息/任务不存在是 404，正文与 workflow choice 校验
// 失败是 400。
func respondTaskMessageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kanban.ErrEmptyActivityBody):
		respondError(w, http.StatusBadRequest, err)
	case errors.Is(err, kanban.ErrTaskClosed):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrCommentConflict), errors.Is(err, kanban.ErrQueuedMessageConflict):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrMessageNotFound), errors.Is(err, kanban.ErrActivityNotFound),
		errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusNotFound, err)
	case strings.Contains(err.Error(), "belongs to task"),
		strings.Contains(err.Error(), "belongs to root"):
		respondError(w, http.StatusNotFound, err)
	case strings.Contains(err.Error(), "invalid workflow_choice"),
		strings.Contains(err.Error(), "workflow_version_id required"):
		respondError(w, http.StatusBadRequest, err)
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}