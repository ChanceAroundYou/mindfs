package api

import (
	"context"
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

// localTaskGatewayKey marks requests authenticated by the local task gateway.
type localTaskGatewayKey struct{}
type localWorkerMessageKey struct{}

// IsLocalTaskGateway reports whether the request passed the local task gateway.
func IsLocalTaskGateway(ctx context.Context) bool {
	return LocalTaskNodeID(ctx) != ""
}

// LocalTaskNodeID is set only by the authenticated local task gateway.
func LocalTaskNodeID(ctx context.Context) string {
	v, _ := ctx.Value(localTaskGatewayKey{}).(string)
	return v
}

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
	targetNode := strings.TrimSpace(r.URL.Query().Get("node"))
	isLocal := localAgentIsLocalTarget(h, targetNode)
	taskID := taskIDFromTaskSuffix(suffix)
	if isLocal && targetNode != "" {
		targetNode = h.NodeName
	}
	if isLocal && identity.Role == agentgw.RoleChat && h.AppContext != nil &&
		identity.UserID != "" && identity.UserID == h.AppContext.RuntimeUserID() &&
		identity.NodeName == h.NodeName && h.NodeID != "" && identity.RootID != "" && identity.SessionKey != "" &&
		identity.TaskID == "" && identity.RunflowID == "" && identity.RunflowNodeID == "" {
		r = r.WithContext(context.WithValue(r.Context(), localTaskGatewayKey{}, h.NodeID))
	}

	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if err := validateTaskRoots(r, body); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	action := taskActionFor(r.Method, suffix)
	if isLocal && (h.LocalAgentAuthority != nil || (h.AppContext != nil && h.AppContext.RuntimeUserID() != "")) && identity.Role == agentgw.RoleChat &&
		(action == agentgw.ActionRead || action == agentgw.ActionTaskCreate || action == agentgw.ActionTaskStart) && !IsLocalTaskGateway(r.Context()) {
		respondError(w, http.StatusForbidden, errors.New("local task caller identity mismatch"))
		return
	}
	if _, managed := sessionCaller(r); managed && !isLocal && h.NodeRole.IsController() && identity.Role == agentgw.RoleChat && r.Method == http.MethodGet && h.ChatProjectRead != nil {
		if view := taskPeerView(suffix); view != nil {
			h.forwardChatRead(w, r, identity, view)
			return
		}
	}
	if _, managed := sessionCaller(r); managed && identity.Role == agentgw.RoleChat && isTaskReportPost(r) &&
		(!isLocal || queryOrBodyRoot(r, body, identity.RootID) != identity.RootID) {
		h.sendChatProjectMessage(w, r, identity, taskID, body, isLocal)
		return
	}
	meta := parseLocalAgentGovernanceMeta(r, body)

	if taskID != "" && strings.HasSuffix(suffix, "/escalate") {
		h.serveLocalAgentTaskEscalate(w, r, identity, isLocal, taskID, body)
		return
	}

	if r.Method == http.MethodGet && suffix != "" && suffix != "/overview" &&
		!strings.Contains(strings.Trim(suffix, "/"), "/") {
		// Chat detail reads use the same scope and stop checks as task lists.
		if identity.Role == agentgw.RoleChat {
			pin := agentgw.PolicyInput{Caller: identity, Action: agentgw.ActionRead,
				TargetNode: targetNode, TargetRootID: queryOrBodyRoot(r, body, identity.RootID),
				TargetTaskID: taskID, TargetSessionKey: identity.SessionKey}
			if _, allowed := h.enforceLocalAgentPolicy(w, r, pin, "task read "+taskID, nil); !allowed {
				return
			}
		}
		h.serveLocalAgentTaskDetail(w, r, identity, targetNode, isLocal, taskID)
		return
	}

	// A tokenless CLI has local authority only; never forward it as an agent.
	if action == agentgw.ActionTaskArchive && !isLocal && identity.Role == agentgw.RoleLocalCLI && len(r.Header.Values(callerTokenHeaderName)) == 0 {
		respondError(w, http.StatusForbidden, errors.New("authenticated caller required for remote archive"))
		return
	}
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
	if identity.Role == agentgw.RoleWorker && isTaskReportPost(r) {
		if !isLocal || identity.NodeName == "" || !localAgentIsLocalTarget(h, identity.NodeName) ||
			(h.AppContext != nil && h.AppContext.RuntimeUserID() != "" && identity.UserID != h.AppContext.RuntimeUserID()) ||
			taskID == "" || pin.TargetRootID != identity.RootID || identity.RootID == "" || identity.SessionKey == "" {
			respondError(w, http.StatusForbidden, errors.New("worker message target identity mismatch"))
			return
		}
		// Project references use the stable ID, while the runtime exposes the display name.
		if h.NodeID != "" {
			pin.Caller.NodeName, pin.TargetNode = h.NodeID, h.NodeID
		}
		r = r.WithContext(context.WithValue(r.Context(), localWorkerMessageKey{}, true))
	}
	summary := "task " + string(action) + " " + taskID
	decision, allowed := h.enforceLocalAgentPolicy(w, r, pin, summary, map[string]any{"task_id": taskID})
	if !allowed {
		return
	}

	if isLocal {
		query, qerr := prepareLocalAgentForwardQuery(r.URL.RawQuery, true, pin.TargetRootID, true)
		if qerr != nil {
			respondError(w, http.StatusBadRequest, qerr)
			return
		}
		if action == agentgw.ActionTaskDelete || (r.Method == http.MethodGet && strings.HasSuffix(suffix, "/runflow/nodes")) {
			// The kanban DELETE handler reads root_id; the CLI sends root.
			q, _ := url.ParseQuery(query) // already validated by prepareLocalAgentForwardQuery
			if root := q.Get("root"); root != "" {
				q.Set("root_id", root)
			}
			query = q.Encode()
		}
		body = defaultTaskBodyRoot(body, pin.TargetRootID)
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
	if action == agentgw.ActionTaskStart {
		h.forwardLifecycleTaskStart(w, r, identity, targetNode, suffix, body, pin, decision)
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
	if isLocal {
		if detail.Task.RootID != rootID {
			respondError(w, http.StatusNotFound, errInvalidRequest("task not found"))
			return
		}
		if identity.Role == agentgw.RoleChat {
			detail.Dispatch = h.AppContext.Kanban.TaskDispatchStatus(r.Context(), detail.Task)
		}
		writeJSONStatus(w, http.StatusOK, h.withTaskWake(r, detail))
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
	case strings.HasSuffix(suffix, "/start"), strings.HasSuffix(strings.TrimRight(suffix, "/"), "/run-now"):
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

// validateTaskRoots prevents authorizing one root while the target handler uses another.
func validateTaskRoots(r *http.Request, body []byte) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return errInvalidRequest("invalid query string")
	}
	var selected string
	check := func(value string) error {
		if value == "" {
			return nil
		}
		if strings.TrimSpace(value) != value || (selected != "" && selected != value) {
			return errInvalidRequest("conflicting task roots")
		}
		selected = value
		return nil
	}
	for _, key := range []string{"root", "root_id"} {
		if len(q[key]) > 1 {
			return errInvalidRequest("duplicate task root")
		}
		if err := check(q.Get(key)); err != nil {
			return err
		}
	}
	var payload map[string]json.RawMessage
	if len(body) > 0 && json.Unmarshal(body, &payload) == nil {
		for _, key := range []string{"root", "root_id"} {
			if raw, ok := payload[key]; ok {
				var value string
				if json.Unmarshal(raw, &value) != nil {
					return errInvalidRequest("invalid task root")
				}
				if err := check(value); err != nil {
					return err
				}
			}
		}
	}
	return nil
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
