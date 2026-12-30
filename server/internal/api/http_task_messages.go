package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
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
		RootID            string                           `json:"root_id"`
		Body              string                           `json:"body"`
		WorkflowChoice    string                           `json:"workflow_choice"`
		WorkflowVersionID *string                          `json:"workflow_version_id"`
		ClientMessageID   string                           `json:"client_message_id"`
		Agent             string                           `json:"agent"`
		Model             string                           `json:"model"`
		Effort            string                           `json:"effort"`
		FastService       string                           `json:"fast_service"`
		AgentMode         string                           `json:"agent_mode"`
		Origin            string                           `json:"origin"`
		Source            string                           `json:"source"`
		Timeline          string                           `json:"timeline"`
		ReplyID           string                           `json:"reply_id"`
		ReplyToID         string                           `json:"reply_to_id"`
		Attachments       []kanban.ProjectDialogAttachment `json:"attachments"`
		Scope             string                           `json:"scope"`
		ProjectID         string                           `json:"project_id"`
		ContextKey        string                           `json:"context_key"`
		NodeID            string                           `json:"node_id"`
		RootInstance      string                           `json:"root_instance"`
		Revision          int64                            `json:"revision"`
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
	workerReport, _ := r.Context().Value(localWorkerMessageKey{}).(bool)
	if workerReport {
		req.Origin, req.Source = "worker", "worker"
		req.WorkflowChoice, req.WorkflowVersionID = "", nil
		req.Agent, req.Model, req.Effort = "", "", ""
		req.FastService, req.AgentMode = "", ""
		req.Timeline, req.ReplyID, req.ReplyToID = "", "", ""
		req.Attachments = nil
	} else if strings.TrimSpace(req.Origin) == "worker" {
		respondError(w, http.StatusForbidden, errInvalidRequest("worker origin requires authenticated worker"))
		return
	}
	// 项目主对话复用同一入口但不创建空 Task：显式 scope=project / project_id，
	// 或路径 id 使用 project:<projectID> 时进入项目对话存储。
	if projectID, contextKey, ok := projectDialogRequestScope(taskID, req.Scope, req.ProjectID, req.ContextKey); ok && !workerReport {
		nodeID := strings.TrimSpace(req.NodeID)
		if nodeID == "" {
			nodeID = strings.TrimSpace(r.URL.Query().Get("node_id"))
		}
		rootInstance := strings.TrimSpace(req.RootInstance)
		if rootInstance == "" {
			rootInstance = strings.TrimSpace(r.URL.Query().Get("root_instance"))
		}
		revision := req.Revision
		if contextKey == "" {
			contextKey = kanban.ProjectMainContextKey
		}
		// 仅补全客户端省略的字段，显式给出的目标由收件事务核对。
		if nodeID == "" || rootInstance == "" || revision == 0 {
			binding, found, err := svc.ResolveProjectContext(r.Context(), rootID, projectID, contextKey)
			if err != nil {
				respondTaskMessageError(w, err)
				return
			}
			if !found {
				binding.NodeID, binding.RootInstance, binding.Revision = "local", rootID, 1
			}
			if nodeID == "" {
				nodeID = binding.NodeID
			}
			if rootInstance == "" {
				rootInstance = binding.RootInstance
			}
			if revision == 0 {
				revision = binding.Revision
			}
		}
		msg, queued, err := svc.PostProjectDialogMessage(r.Context(), kanban.ProjectDialogMessageInput{
			RootID:          rootID,
			Ref:             projectref.ProjectRef{ProjectID: projectID, NodeID: nodeID, RootID: rootID, RootInstance: rootInstance, Revision: revision},
			ContextKey:      contextKey,
			Body:            req.Body,
			ClientMessageID: strings.TrimSpace(req.ClientMessageID),
			ReplyID:         strings.TrimSpace(req.ReplyID),
			ReplyToID:       strings.TrimSpace(req.ReplyToID),
			Origin:          strings.TrimSpace(req.Origin),
			Source:          strings.TrimSpace(req.Source),
			Timeline:        strings.TrimSpace(req.Timeline),
			Attachments:     req.Attachments,
		})
		if err != nil {
			respondTaskMessageError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"message": msg, "queued": queued})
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
		Origin:            strings.TrimSpace(req.Origin),
		Source:            strings.TrimSpace(req.Source),
		Timeline:          strings.TrimSpace(req.Timeline),
		ReplyID:           strings.TrimSpace(req.ReplyID),
		ReplyToID:         strings.TrimSpace(req.ReplyToID),
		Attachments:       req.Attachments,
	})
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	if !workerReport {
		msg.ProjectRouting = taskMessageProjectRouting(r, svc, rootID, taskID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"message": msg, "queued": queued})
}

// handleTaskMessagesList handles GET /api/tasks/{id}/messages?root_id=&state=.
// 返回未消费的任务留言：{"messages": [...]}。state 为空时返回全部未消费行
// （queued / pending_phase / needs_user / blocked / unknown）。
//
// 项目分支另认可选的 message_id：给出时只读回那一条消息的答复结果
// （{"result": ...}），不给时保持上面的列表响应。普通 task 路由不认该参数，
// 行为与旧版一致。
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
	if projectID, contextKey, ok := projectDialogRequestScope(taskID, r.URL.Query().Get("scope"), r.URL.Query().Get("project_id"), r.URL.Query().Get("context_key")); ok {
		if messageID := strings.TrimSpace(r.URL.Query().Get("message_id")); messageID != "" {
			respondProjectDialogMessageResult(w, r, svc, rootID, projectID, contextKey, messageID)
			return
		}
		messages, err := svc.ProjectDialogMessages(r.Context(), rootID, projectID, contextKey)
		if err != nil {
			respondTaskMessageError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"messages": messages})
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
	if len(messages) > 0 {
		routing := taskMessageProjectRouting(r, svc, rootID, taskID)
		for i := range messages {
			if messages[i].TargetKind == kanban.MessageTargetRouter && messages[i].Origin != "worker" {
				messages[i].ProjectRouting = routing
			}
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"messages": messages})
}

// This is a snapshot of the task's routing prerequisites, never a receipt.
// Recheck the binding on reads without rewriting queued input.
func taskMessageProjectRouting(r *http.Request, svc *kanban.Service, rootID, taskID string) string {
	p, err := svc.ProjectTaskRoute(r.Context(), rootID, taskID)
	if err != nil || !p.Eligible {
		return "unconfirmed"
	}
	return ""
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

// projectDialogRequestScope 判断请求是否指向项目主对话。路径 id 为
// project:<project_id>，或显式 scope=project / 非空 project_id 时走项目对话，
// 不经过 Task 存储。context_key 为空时默认 project-main（由 kanban 归一）。
func projectDialogRequestScope(taskID, scope, projectID, contextKey string) (string, string, bool) {
	scope = strings.ToLower(strings.TrimSpace(scope))
	projectID = strings.TrimSpace(projectID)
	contextKey = strings.TrimSpace(contextKey)
	if strings.HasPrefix(strings.ToLower(taskID), "project:") {
		if projectID == "" {
			projectID = strings.TrimSpace(taskID[len("project:"):])
		}
		return projectID, contextKey, true
	}
	if scope == "project" || projectID != "" {
		return projectID, contextKey, true
	}
	return "", "", false
}

// respondProjectDialogMessageResult 按精确 message_id 只读回一条项目对话消息的
// 答复（#269 的 ProjectDialogResult）。binding 严格由 URL 的 root/project/context
// 与服务端权威 ProjectContext 构造：调用方给的 owner / session / version / node
// 一律不采信，也不能把读取拉回旧绑定。received / consumed 只回阶段不回正文；
// 撤权、坏证据、缺失与跨目标一律报错且不泄漏正文。本入口只读，不改收据与投影。
func respondProjectDialogMessageResult(w http.ResponseWriter, r *http.Request, svc *kanban.Service,
	rootID, projectID, contextKey, messageID string) {
	if projectID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("project_id required"))
		return
	}
	if strings.TrimSpace(contextKey) == "" {
		contextKey = kanban.ProjectMainContextKey
	}
	binding, found, err := svc.ResolveProjectContext(r.Context(), rootID, projectID, contextKey)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	if !found {
		respondError(w, http.StatusNotFound, errInvalidRequest("project context not found"))
		return
	}
	result, err := svc.ProjectDialogResult(r.Context(), binding, messageID)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"result": result})
}

// respondTaskMessageError 把任务消息入口的错误映射成状态码：终态任务拒收
// 与幂等冲突是 409，消息/任务不存在是 404，正文与 workflow choice 校验
// 失败是 400。
func respondTaskMessageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kanban.ErrEmptyActivityBody):
		respondError(w, http.StatusBadRequest, err)
	case errors.Is(err, kanban.ErrProjectInvalidRef),
		errors.Is(err, kanban.ErrProjectContextInvalidKey),
		errors.Is(err, kanban.ErrProjectDialogResultInvalid):
		respondError(w, http.StatusBadRequest, err)
	case errors.Is(err, kanban.ErrTaskClosed), errors.Is(err, kanban.ErrProjectInboxTargetMismatch),
		errors.Is(err, kanban.ErrProjectDialogResultTargetMismatch),
		errors.Is(err, kanban.ErrProjectDialogResultEvidenceMissing),
		errors.Is(err, kanban.ErrProjectInboxRevoked):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrCommentConflict), errors.Is(err, kanban.ErrQueuedMessageConflict):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrMessageNotFound), errors.Is(err, kanban.ErrActivityNotFound),
		errors.Is(err, kanban.ErrProjectDialogResultNotFound), errors.Is(err, sql.ErrNoRows):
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
