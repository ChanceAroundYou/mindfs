package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// handleLocalAgentTasks is the task-domain gateway. Data-plane calls run
// in-process locally or through AgentRouter.DoNode on a remote node.
func (h *HTTPHandler) handleLocalAgentTasks(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	suffix := localAgentTaskSuffix(r)
	if parts := strings.Split(strings.Trim(suffix, "/"), "/"); len(parts) == 2 && (parts[1] == "pause" || parts[1] == "resume") {
		http.NotFound(w, r)
		return
	}
	isOperator := identity.Role == agentgw.RoleOperator && strings.TrimSpace(identity.UserID) != ""
	// Check before forwarding: a managed caller must never change task visibility.
	if r.Method == http.MethodPost && strings.HasSuffix(strings.TrimRight(suffix, "/"), "/archive") && !isOperator && !h.directLocalCLI(r, identity, r.URL.Query().Get("node")) {
		decision := agentgw.PolicyDecision{
			Decision:     agentgw.DecisionFailClosed,
			ActionStatus: "fail_closed",
			ExitCode:     13,
			Code:         "user_action_required",
			Message:      "task archive requires user action",
		}
		writeGovernanceResponse(w, http.StatusForbidden, decision, map[string]any{
			"error":   "task archive requires user action",
			"message": "task archive requires user action: sign in as the primary account with --operator-stdin or use the web UI",
			"code":    "user_action_required",
		})
		return
	}
	targetNode := strings.TrimSpace(r.URL.Query().Get("node"))
	isLocal := localAgentIsLocalTarget(h, targetNode)
	taskID := taskIDFromTaskSuffix(suffix)

	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	meta := parseLocalAgentGovernanceMeta(r, body)

	if taskID != "" && strings.HasSuffix(suffix, "/escalate") {
		h.serveLocalAgentTaskEscalate(w, r, identity, isLocal, taskID, body)
		return
	}

	if r.Method == http.MethodGet && suffix != "" && suffix != "/overview" &&
		!strings.Contains(strings.Trim(suffix, "/"), "/") {
		h.serveLocalAgentTaskDetail(w, r, identity, targetNode, isLocal, taskID)
		return
	}

	action := taskActionFor(r.Method, suffix)
	pin := agentgw.PolicyInput{
		Caller:           identity,
		Action:           action,
		TargetNode:       targetNode,
		TargetRootID:     queryOrBodyRoot(r, body, identity.RootID),
		TargetTaskID:     taskID,
		TargetSessionKey: identity.SessionKey,
		Confirm:          meta.Confirm,
		Reason:           meta.Reason,
	}
	summary := "task " + string(action) + " " + taskID
	if _, allowed := h.enforceLocalAgentPolicy(w, r, pin, summary, map[string]any{"task_id": taskID}); !allowed {
		return
	}

	if isLocal {
		query, qerr := prepareLocalAgentForwardQuery(r.URL.RawQuery, true, identity.RootID, true)
		if qerr != nil {
			respondError(w, http.StatusBadRequest, qerr)
			return
		}
		if action == agentgw.ActionTaskDelete {
			// The kanban DELETE handler reads root_id; the CLI sends root.
			q, _ := url.ParseQuery(query) // already validated by prepareLocalAgentForwardQuery
			if root := q.Get("root"); root != "" {
				q.Set("root_id", root)
			}
			query = q.Encode()
		}
		body = defaultTaskBodyRoot(body, identity.RootID)
		path := "/api/tasks" + suffix
		if query != "" {
			path += "?" + query
		}
		h.replayLocalAgentRequest(w, r, path, body)
		return
	}
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent gateway router not available"))
		return
	}
	query, qerr := prepareLocalAgentForwardQuery(r.URL.RawQuery, false, identity.RootID, false)
	if qerr != nil {
		respondError(w, http.StatusBadRequest, qerr)
		return
	}
	path := "/api/tasks" + suffix
	if query != "" {
		path += "?" + query
	}
	resp, rerr := h.AgentRouter.DoNode(r.Context(), identity.UserID, targetNode, r.Method, path, body)
	h.writeAgentResponse(w, resp, rerr)
}

func (h *HTTPHandler) serveLocalAgentTaskDetail(
	w http.ResponseWriter,
	r *http.Request,
	identity agentgw.CallerIdentity,
	targetNode string,
	isLocal bool,
	taskRef string,
) {
	rootID := firstNonEmpty(r.URL.Query().Get("root"), identity.RootID)
	detail, found, err := h.localAgentTaskDetail(r, identity.UserID, targetNode, isLocal, rootID, taskRef)
	if err != nil {
		respondError(w, http.StatusBadGateway, err)
		return
	}
	if !found {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"error": "task not found"})
		return
	}
	writeJSONStatus(w, http.StatusOK, detail)
}

func (h *HTTPHandler) localAgentTaskDetail(
	r *http.Request,
	userID, targetNode string,
	isLocal bool,
	rootID, taskRef string,
) (kanban.TaskDetail, bool, error) {
	wantID, wantNumber := normalizeTaskRef(taskRef)
	if wantID == "" && wantNumber <= 0 {
		return kanban.TaskDetail{}, false, nil
	}
	var details []kanban.TaskDetail
	if isLocal {
		if h.AppContext == nil || h.AppContext.Kanban == nil {
			return kanban.TaskDetail{}, false, errInvalidRequest("kanban service not available")
		}
		if wantID != "" {
			detail, err := h.AppContext.Kanban.GetTask(r.Context(), rootID, wantID)
			if errors.Is(err, sql.ErrNoRows) {
				return kanban.TaskDetail{}, false, nil
			}
			if err != nil {
				return kanban.TaskDetail{}, false, err
			}
			return detail, true, nil
		}
		items, err := h.AppContext.Kanban.ListTaskDetails(r.Context(), rootID, kanban.ListTasksOptions{TaskNumber: wantNumber, Limit: 1})
		if err != nil {
			return kanban.TaskDetail{}, false, err
		}
		details = items
	} else {
		if h.AgentRouter == nil {
			return kanban.TaskDetail{}, false, errInvalidRequest("agent gateway router not available")
		}
		q := url.Values{}
		q.Set("root", rootID)
		q.Set("limit", "1")
		if wantID != "" {
			q.Set("task_id", wantID)
		}
		if wantNumber > 0 {
			q.Set("task_number", strconv.Itoa(wantNumber))
		}
		resp, err := h.AgentRouter.DoNode(r.Context(), userID, targetNode, http.MethodGet, "/api/tasks?"+q.Encode(), nil)
		if err != nil {
			return kanban.TaskDetail{}, false, err
		}
		var payload struct {
			Items []kanban.TaskDetail `json:"items"`
		}
		if err := json.Unmarshal(resp.Body, &payload); err != nil {
			return kanban.TaskDetail{}, false, err
		}
		details = payload.Items
	}
	for _, d := range details {
		if wantID != "" && d.Task.ID == wantID {
			return d, true, nil
		}
		if wantNumber > 0 && d.Task.TaskNumber == wantNumber {
			return d, true, nil
		}
	}
	return kanban.TaskDetail{}, false, nil
}

func normalizeTaskRef(ref string) (string, int) {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "#") {
		if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil {
			return "", n
		}
		return ref, 0
	}
	return ref, 0
}

func taskIDFromTaskSuffix(suffix string) string {
	trimmed := strings.Trim(strings.TrimSpace(suffix), "/")
	if trimmed == "" || trimmed == "overview" {
		return ""
	}
	if idx := strings.Index(trimmed, "/"); idx >= 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func localAgentTaskSuffix(r *http.Request) string {
	const marker = "/local/api/agent/tasks"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.Trim(strings.TrimSpace(rest), "/")
	if rest == "" {
		return ""
	}
	return "/" + rest
}

func taskActionFor(method, suffix string) agentgw.ActionKind {
	if method == http.MethodGet || method == http.MethodHead {
		return agentgw.ActionRead
	}
	// 统一任务消息接口（POST/DELETE /messages）是消息域变更，不是任务生命周期
	// 变更：DELETE /messages/{messageId} 撤回单条留言，与发消息同属 L2
	// task.message，不能落到 L3 task.delete（整任务销毁）或 task.cancel（取消任务）。
	if taskMessagesPath(suffix) {
		return agentgw.ActionTaskMessage
	}
	if method == http.MethodDelete {
		return agentgw.ActionTaskDelete
	}
	switch {
	case suffix == "":
		return agentgw.ActionTaskCreate
	case strings.HasSuffix(suffix, "/start"):
		return agentgw.ActionTaskStart
	case strings.HasSuffix(strings.TrimRight(suffix, "/"), "/archive"):
		return agentgw.ActionTaskArchive
	case strings.HasSuffix(suffix, "/complete"):
		return agentgw.ActionTaskComplete
	case strings.HasSuffix(suffix, "/cancel"):
		return agentgw.ActionTaskCancel
	case strings.HasSuffix(suffix, "/reopen"):
		return agentgw.ActionTaskReopen
	case strings.HasSuffix(suffix, "/terminate"):
		return agentgw.ActionTaskTerminate
	default:
		// Unlisted mutations stay L2: chat self-manages, worker needs a human.
		return agentgw.ActionTaskMutation
	}
}

// taskMessagesPath reports whether the suffix targets the unified task message
// interface: /{taskID}/messages or /{taskID}/messages/{messageID}. The first
// segment is the task id, so only the segment after it decides; a task literally
// named "messages" with another action is not a message path.
func taskMessagesPath(suffix string) bool {
	trimmed := strings.Trim(strings.TrimSpace(suffix), "/")
	if trimmed == "" {
		return false
	}
	parts := strings.Split(trimmed, "/")
	return len(parts) >= 2 && parts[1] == "messages"
}

func queryOrBodyRoot(r *http.Request, body []byte, fallback string) string {
	if root := strings.TrimSpace(r.URL.Query().Get("root")); root != "" {
		return root
	}
	if root := strings.TrimSpace(r.URL.Query().Get("root_id")); root != "" {
		return root
	}
	if len(body) > 0 {
		var payload struct {
			RootID string `json:"root_id"`
			Root   string `json:"root"`
		}
		if json.Unmarshal(body, &payload) == nil {
			if payload.RootID != "" {
				return payload.RootID
			}
			if payload.Root != "" {
				return payload.Root
			}
		}
	}
	return fallback
}

func defaultTaskBodyRoot(body []byte, rootID string) []byte {
	if len(body) == 0 || strings.TrimSpace(rootID) == "" {
		return body
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return body
	}
	if _, hasRoot := payload["root_id"]; hasRoot {
		return body
	}
	if _, hasRoot := payload["root"]; hasRoot {
		return body
	}
	payload["root_id"] = rootID
	updated, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return updated
}
