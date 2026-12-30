package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mindfs/internal/mcpserver"
	"mindfs/internal/runtimecap"
)

// sessionReplyMode maps the shared --wait / wait parameter to wire reply_mode
// so `mindfs session send` and MCP `session_send` speak the same envelope.
func sessionReplyMode(wait bool) string {
	if wait {
		return runtimecap.ReplyModeWait
	}
	return runtimecap.ReplyModeAsync
}

// mapCapabilityError applies the shared CLI/MCP error semantics:
//   - target_is_task_session + wait => wait_unavailable (4a not implemented;
//     the real entry is task message, send-and-continue);
//   - capability codes keep their code, canonical guidance and exit 13.
func mapCapabilityError(err error, waitRequested bool) error {
	if err == nil {
		return nil
	}
	var gw *agentGatewayError
	if !errors.As(err, &gw) {
		return err
	}
	code := strings.TrimSpace(gw.Code)
	if code == "target_is_task_session" && waitRequested {
		message := runtimecap.MessageFor(runtimecap.CodeWaitUnavailable)
		if taskID := gatewayBodyString(gw, "task_id"); taskID != "" {
			message += " (task_id=" + taskID + ")"
		}
		return capabilityRejection(runtimecap.CodeWaitUnavailable, message)
	}
	if !runtimecap.IsCapabilityCode(code) {
		return err
	}
	canonical := runtimecap.MessageFor(code)
	detail := strings.TrimSpace(gw.Message)
	message := detail
	switch {
	case message == "":
		message = canonical
	case canonical != "" && !strings.Contains(message, canonical):
		message += "; " + canonical
	}
	return capabilityRejection(code, message)
}

func capabilityRejection(code, message string) *agentGatewayError {
	if strings.TrimSpace(message) == "" {
		message = runtimecap.MessageFor(code)
	}
	body := runtimecap.ErrorBody(code, message)
	return &agentGatewayError{
		Status:   http.StatusConflict,
		Action:   "rejected",
		Code:     code,
		Message:  message,
		ExitCode: exitDenied,
		Body:     json.RawMessage(body),
	}
}

func capabilityRejectionError(code, message string) error {
	gw := capabilityRejection(code, message)
	if len(gw.Body) > 0 {
		return errors.New(strings.TrimSpace(string(gw.Body)))
	}
	return gw
}

func gatewayBodyString(gw *agentGatewayError, key string) string {
	if gw == nil || len(gw.Body) == 0 {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal(gw.Body, &payload); err != nil {
		return ""
	}
	value, _ := payload[key].(string)
	return strings.TrimSpace(value)
}

// capabilityCall is the MCP counterpart of sessionSend's error mapping: it
// forwards the HTTP call and renders capability rejections as the same
// structured body the CLI prints.
func (m *mcpToolset) capabilityCall(ctx context.Context, method, path string, body any, wait bool) (map[string]any, error) {
	var out map[string]any
	if _, err := m.client.Do(ctx, method, path, body, &out); err != nil {
		normalized := mapCapabilityError(err, wait)
		var gw *agentGatewayError
		if errors.As(normalized, &gw) && len(gw.Body) > 0 {
			return nil, errors.New(strings.TrimSpace(string(gw.Body)))
		}
		return nil, normalized
	}
	if out == nil {
		out = map[string]any{"ok": true}
	}
	return out, nil
}

func (m *mcpToolset) taskMessage(ctx context.Context, args map[string]any) (any, error) {
	if err := validateTaskArgs("task_message", args, taskMessageMCPProperties()); err != nil {
		return nil, err
	}
	if argBool(args, "wait") {
		return nil, capabilityRejectionError(runtimecap.CodeWaitUnavailable, "")
	}
	if strings.TrimSpace(argString(args, "timeout")) != "" {
		return nil, fmt.Errorf("timeout requires wait=true")
	}
	id, err := mcpRequired(args, "task_id")
	if err != nil {
		return nil, err
	}
	text, err := mcpRequired(args, "body")
	if err != nil {
		return nil, err
	}
	choice, versionID, err := normalizeWorkflowSelection(argString(args, "workflow"), argString(args, "workflow_version_id"))
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	body := map[string]any{"body": text}
	setQueryBody(body, "root_id", root)
	setQueryBody(body, "agent", argString(args, "agent"))
	setQueryBody(body, "workflow_choice", choice)
	setQueryBody(body, "workflow_version_id", versionID)
	return m.capabilityCall(ctx, http.MethodPost, sessionGatewayPath("tasks", url.PathEscape(id)+"/messages", node), body, false)
}

func (m *mcpToolset) sessionSendTool() mcpserver.Tool {
	return mcpserver.Tool{
		Name: "session_send",
		Description: "向一个会话留言。默认异步（reply_mode=async：受理后立即返回，当前回合可继续工作）；" +
			"wait=true 时等待回合结束（仅普通 chat 会话支持；任务/负责人通道不可用，返回 wait_unavailable）；" +
			"timeout 为 --wait 总预算（Go duration，默认 5m，上限 30m）。",
		InputSchema: mcpSchema([]string{"session_id", "message"}, map[string]any{
			"session_id": mcpString("会话 key"),
			"message":    mcpString("留言内容"),
			"root_id":    mcpString("已登记的项目根 ID，可选"),
			"wait":       map[string]any{"type": "boolean", "description": "是否等待回合结束（仅普通 chat 会话；任务/负责人通道返回 wait_unavailable）"},
			"timeout":    mcpString("wait 的总预算，Go duration（默认 5m，上限 30m）"),
			"node":       mcpString("目标节点，可选；不填或 local 表示本节点"),
		}),
		Call: m.sessionSend,
	}
}

func (m *mcpToolset) sessionSendManaged(ctx context.Context, args map[string]any) (any, error) {
	sessionID, err := mcpRequired(args, "session_id")
	if err != nil {
		return nil, err
	}
	message, err := mcpRequired(args, "message")
	if err != nil {
		return nil, err
	}
	wait := argBool(args, "wait")
	timeoutRaw := strings.TrimSpace(argString(args, "timeout"))
	var total time.Duration
	if wait {
		total, err = parseSessionWaitTimeout(timeoutRaw)
		if err != nil {
			return nil, err
		}
	} else if timeoutRaw != "" {
		return nil, fmt.Errorf("timeout requires wait=true")
	}
	root, node := m.scope(args)
	body := map[string]any{
		"root_id": root,
		"message": message,
		"sender":  map[string]any{"reply_mode": sessionReplyMode(wait)},
	}
	out, err := m.capabilityCall(ctx, http.MethodPost,
		withQuery(sessionGatewayPath("sessions", sessionID+"/messages", node), rootQuery(root)), body, wait)
	if err != nil || !wait {
		return out, err
	}
	requestID := strOf(out["request_id"])
	if requestID == "" {
		return out, nil
	}
	result, waitErr := pollSessionTurn(ctx, m.client, sessionID, requestID, root, node, total)
	if waitErr != nil {
		normalized := mapCapabilityError(waitErr, true)
		var gw *agentGatewayError
		if errors.As(normalized, &gw) && len(gw.Body) > 0 {
			return nil, errors.New(strings.TrimSpace(string(gw.Body)))
		}
		return nil, normalized
	}
	switch status := strOf(result["status"]); status {
	case "completed":
		return result, nil
	case "failed", "cancelled":
		return nil, fmt.Errorf("%s: %s", status, firstNonEmpty(strOf(result["error"]), strOf(result["error_message"]), "no error message"))
	case "awaiting_user":
		return nil, fmt.Errorf("awaiting_user: %s", firstNonEmpty(strOf(result["question_summary"]), "agent is waiting for user input"))
	default:
		return result, nil
	}
}

var (
	errSessionWaitBudget      = errors.New("session wait budget exhausted")
	errSessionWaitInterrupted = errors.New("session wait interrupted")
)

// pollSessionTurn drives the existing turns/{id}/wait endpoint in relay-sized
// slices. It returns the terminal status map (completed / failed / cancelled /
// awaiting_user) or one of the wait errors above.
func pollSessionTurn(ctx context.Context, client *agentCLIClient, key, requestID, root, node string, total time.Duration) (map[string]any, error) {
	start := time.Now()
	targetNode := firstNonEmpty(node, client.node)
	for {
		if ctx.Err() != nil {
			return nil, errSessionWaitInterrupted
		}
		remaining := total - time.Since(start)
		if remaining <= 0 {
			return nil, errSessionWaitBudget
		}
		slice := remaining
		if slice > sessionWaitSliceDuration {
			slice = sessionWaitSliceDuration
		}
		q := rootQuery(root)
		setQuery(q, "timeout", strconv.Itoa(max(1, int((slice+500*time.Millisecond).Seconds())))+"s")
		path := withQuery(sessionGatewayPath("sessions", key+"/turns/"+url.PathEscape(requestID)+"/wait", targetNode), q)
		var result map[string]any
		if _, err := client.Do(ctx, http.MethodGet, path, nil, &result); err != nil {
			if ctx.Err() != nil {
				return nil, errSessionWaitInterrupted
			}
			return nil, err
		}
		switch strOf(result["status"]) {
		case "completed", "failed", "cancelled", "awaiting_user":
			return result, nil
		case "timeout":
			continue
		default:
			// queued / running / unknown state keep polling within the budget.
		}
	}
}
