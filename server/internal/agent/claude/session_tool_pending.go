package claude

import (
	"strings"

	types "mindfs/server/internal/agent/types"
)

func (s *session) trackPendingToolCall(toolCall types.ToolCall) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if toolCall.Kind == types.ToolKindAskUser {
		s.rejectChatSteerLocked()
	}
	s.pendingToolMu.Lock()
	defer s.pendingToolMu.Unlock()
	if strings.TrimSpace(toolCall.CallID) == "" {
		return
	}
	if s.pendingToolCalls == nil {
		s.pendingToolCalls = make(map[string]types.ToolCall)
	}
	key := stringMeta(toolCall.Meta, "toolUseId")
	if key == "" {
		key = toolCall.CallID
	}
	s.pendingToolCalls[key] = toolCall
	if s.pendingToolGen == nil {
		s.pendingToolGen = make(map[string]uint64)
	}
	s.pendingToolGen[key] = s.turnGen
}

func (s *session) hasPendingToolCall(callID string) bool {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return false
	}
	s.pendingToolMu.Lock()
	defer s.pendingToolMu.Unlock()
	_, ok := s.pendingToolCalls[callID]
	return ok
}

// hasAnyPendingToolCall 报告是否还有未收口的工具调用。未知-result 兜底收口据此把
// 「工具在途」判为合法等待，避免把长静默工具误收口。
func (s *session) hasAnyPendingToolCall() bool {
	s.pendingToolMu.Lock()
	defer s.pendingToolMu.Unlock()
	return len(s.pendingToolCalls) > 0
}

func (s *session) cancelPendingToolCall(callID, reason string) (types.ToolCall, bool) {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return types.ToolCall{}, false
	}
	s.pendingToolMu.Lock()
	defer s.pendingToolMu.Unlock()
	if len(s.pendingToolCalls) == 0 {
		return types.ToolCall{}, false
	}
	toolCall, ok := s.pendingToolCalls[callID]
	if !ok {
		return types.ToolCall{}, false
	}
	delete(s.pendingToolCalls, callID)
	delete(s.pendingToolGen, callID)
	toolCall.Status = "failed"
	toolCall.Meta = mergeToolCallMeta(toolCall.Meta, map[string]any{"error": reason, "canceled": true})
	if len(toolCall.Content) == 0 && strings.TrimSpace(reason) != "" {
		toolCall.Content = []types.ToolCallContentItem{{Type: "text", Text: reason}}
	}
	return toolCall, true
}

func (s *session) popPendingToolCall(callID string) (types.ToolCall, bool) {
	s.pendingToolMu.Lock()
	defer s.pendingToolMu.Unlock()

	callID = strings.TrimSpace(callID)
	if callID == "" || len(s.pendingToolCalls) == 0 {
		return types.ToolCall{}, false
	}
	toolCall, ok := s.pendingToolCalls[callID]
	if !ok {
		return types.ToolCall{}, false
	}
	delete(s.pendingToolCalls, callID)
	delete(s.pendingToolGen, callID)
	return toolCall, true
}

func (s *session) popOnlyPendingToolCall() (types.ToolCall, bool) {
	s.pendingToolMu.Lock()
	defer s.pendingToolMu.Unlock()

	if len(s.pendingToolCalls) != 1 {
		return types.ToolCall{}, false
	}
	for callID, toolCall := range s.pendingToolCalls {
		// 无法关联 ID 的工具结果不能替用户关闭当前提问。
		if toolCall.Kind == types.ToolKindAskUser {
			return types.ToolCall{}, false
		}
		delete(s.pendingToolCalls, callID)
		delete(s.pendingToolGen, callID)
		return toolCall, true
	}
	return types.ToolCall{}, false
}
