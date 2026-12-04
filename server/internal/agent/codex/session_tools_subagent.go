package codex

import (
	"encoding/json"
	"strings"

	types "mindfs/server/internal/agent/types"
)

// codex 0.172 的 multi-agent 直播协议不再把 spawnAgent 作为 collabAgentToolCall
// 下发：父线程上能看到的只有 tool=wait、receiver_thread_ids 为空的等待项。
// 子代理的出生与收尾改由 subAgentActivity 条目承载（kind=started/interacted/
// completed/interrupted），条目里带 agentThreadId —— 这正是子会话要绑定的线程 id。
//
// 不映射它，live 派发链就完全看不到子代理：不建子会话行、不订阅子线程，
// 列表里只剩导入路径留下的旧行。实测症状见日志
// `unhandled.item.started raw={"type":"item.started","item":{"type":"subAgentActivity"}}`。
type subAgentActivityItem struct {
	ID              string  `json:"id"`
	AgentPath       string  `json:"agentPath"`
	AgentThreadID   string  `json:"agentThreadId"`
	Kind            string  `json:"kind"`
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoningEffort"`
}

// mapSubAgentActivity 把一条 subAgentActivity 映射成父会话里的工具卡。
// CallID 用 agentThreadId 而不是条目 id：同一个子代理会有多条活动记录
// （started/interacted/completed），按条目 id 会散成一串卡片。
func mapSubAgentActivity(raw json.RawMessage, started bool) (types.ToolCall, bool) {
	var payload subAgentActivityItem
	if err := json.Unmarshal(raw, &payload); err != nil {
		return types.ToolCall{}, false
	}
	threadID := strings.TrimSpace(payload.AgentThreadID)
	if threadID == "" {
		return types.ToolCall{}, false
	}
	agentPath := strings.TrimSpace(payload.AgentPath)
	name := subAgentName(agentPath, threadID)
	kind := strings.ToLower(strings.TrimSpace(payload.Kind))
	status := "running"
	switch kind {
	case "completed":
		status = "complete"
	case "interrupted":
		status = "failed"
	case "":
		if !started {
			status = "complete"
		}
	}
	meta := map[string]any{
		// 前端按 collabToolCall 渲染这类卡片；rawType 保留 subAgentActivity，
		// 供后端区分来源（ensureSubagentSessions 认的就是它）。
		"rawType":           "collabToolCall",
		"type":              "collabAgentToolCall",
		"tool":              "spawnAgent",
		"status":            status,
		"prompt":            name,
		"agentThreadId":     threadID,
		"agentPath":         agentPath,
		"activityKind":      kind,
		"receiverThreadIds": []string{threadID},
	}
	if model := stringPtrValue(payload.Model); model != "" {
		meta["model"] = model
	}
	if effort := stringPtrValue(payload.ReasoningEffort); effort != "" {
		meta["reasoningEffort"] = effort
	}
	return types.ToolCall{
		CallID:  threadID,
		Title:   subAgentActivityTitle(kind, name),
		Status:  status,
		Kind:    types.ToolKindTask,
		RawType: "subAgentActivity",
		Meta:    meta,
	}, true
}

// subAgentName 取 agentPath 的末段（如 /root/fit_gate_resume -> fit_gate_resume），
// 这是会话树里能直接辨认的名字；没有路径时退回线程 id 短码。
func subAgentName(agentPath, threadID string) string {
	trimmed := strings.Trim(strings.TrimSpace(agentPath), "/")
	if trimmed != "" {
		parts := strings.Split(trimmed, "/")
		if name := strings.TrimSpace(parts[len(parts)-1]); name != "" {
			return name
		}
	}
	if len(threadID) > 8 {
		return threadID[:8]
	}
	return threadID
}

func subAgentActivityTitle(kind, name string) string {
	switch kind {
	case "started":
		return "Spawn " + name
	case "completed":
		return "Subagent " + name + " done"
	case "interrupted":
		return "Subagent " + name + " interrupted"
	default:
		return "Subagent " + name
	}
}
