package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func (s *session) handleUserMessage(msg claudeagent.UserMessage) {
	// Claude tool results do not come back on AssistantMessage. They arrive
	// here, and we map the result onto the earliest pending tool call.
	update, ok := s.toolResultUpdate(msg)
	if !ok {
		return
	}
	if update.Kind == types.ToolKindTask {
		if result, ok := msg.ToolUseResult.(map[string]any); ok {
			if model, ok := result["resolvedModel"].(string); ok {
				s.rememberSubagentSelector(update.CallID, model)
			}
		}
	}
	s.emit(types.Event{
		Type:      types.EventTypeToolUpdate,
		SessionID: s.SessionID(),
		Data:      update,
	})
}

func (s *session) awaitAskUserQuestion(ctx context.Context, qs claudeagent.QuestionSet) (claudeagent.Answers, error) {
	callID := strings.TrimSpace(qs.ToolUseID)
	if callID == "" {
		return nil, errors.New("ask user question missing tool use id")
	}

	s.turnMu.Lock()
	s.chatQuestions++
	s.rejectChatSteerLocked()
	s.turnMu.Unlock()
	defer func() { s.turnMu.Lock(); s.chatQuestions--; s.turnMu.Unlock() }()
	waiter := make(chan askUserAnswerResult, 1)
	s.questionMu.Lock()
	if s.questionWaits == nil {
		s.questionWaits = make(map[string]chan askUserAnswerResult)
	}
	if _, exists := s.questionWaits[callID]; exists {
		s.questionMu.Unlock()
		return nil, errors.New("ask user question already pending: " + callID)
	}
	s.questionWaits[callID] = waiter
	s.questionMu.Unlock()

	call := askUserQuestionToolCall(qs)
	s.showAskUser(call)

	var result askUserAnswerResult
	select {
	case result = <-waiter:
	case <-ctx.Done():
		// 取消与投递竞争时，只有还持有登记的那一方能收口。已领取的答案仍须确认。
		s.questionMu.Lock()
		if s.questionWaits[callID] == waiter {
			delete(s.questionWaits, callID)
			s.questionMu.Unlock()
			s.cancelAskUser(callID, ctx.Err())
			return nil, ctx.Err()
		}
		s.questionMu.Unlock()
		result = <-waiter
	}
	if result.err != nil {
		// 取消可能早于 showAskUser 登记工具卡。按 ID 取走卡片，重复收口无副作用。
		s.cancelAskUser(callID, result.err)
		return nil, result.err
	}
	s.publishAskUserAnswer(call, qs.Questions, result.answers)
	close(result.published)
	return result.answers, nil
}

// 同一提问可能先从工具消息或权限回调到达。只登记一次，迟到的副本不能重新挂起。
func (s *session) showAskUser(call types.ToolCall) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	if !s.claimAskUserEmit(call.CallID) {
		return
	}
	s.trackPendingToolCall(call)
	s.emitLocked(types.Event{Type: types.EventTypeToolCall, SessionID: s.SessionID(), Data: call})
}

func (s *session) publishAskUserAnswer(call types.ToolCall, questions []claudeagent.QuestionItem, answers claudeagent.Answers) {
	if original, ok := s.popPendingToolCall(call.CallID); ok {
		call.Meta = mergeToolCallMeta(original.Meta, call.Meta)
	}
	// CLI 接收题面键，界面用 q_i 对齐选项。保留实时输入的索引，兼容按题面投递的调用方。
	indexed := make(map[string]string, len(questions))
	for i, q := range questions {
		key := fmt.Sprintf("q_%d", i)
		if value := firstNonEmpty(answers[key], answers[strings.TrimSpace(q.Question)]); value != "" {
			indexed[key] = value
		}
	}
	call.Status = "complete"
	call.Meta["answers"] = indexed
	call.Meta["answeredAt"] = time.Now().UTC().Format(time.RFC3339Nano)
	s.emit(types.Event{Type: types.EventTypeToolUpdate, SessionID: s.SessionID(), Data: call})
}

func askUserQuestionToolCall(qs claudeagent.QuestionSet) types.ToolCall {
	questions := make([]types.AskUserQuestionItem, 0, len(qs.Questions))
	for _, question := range qs.Questions {
		options := make([]types.AskUserQuestionOption, 0, len(question.Options))
		for _, option := range question.Options {
			options = append(options, types.AskUserQuestionOption{
				Label:       option.Label,
				Description: option.Description,
			})
		}
		questions = append(questions, types.AskUserQuestionItem{
			Question:    question.Question,
			Header:      question.Header,
			Options:     options,
			MultiSelect: question.MultiSelect,
		})
	}

	payload := claudeagent.AskUserQuestionInput{Questions: qs.Questions}
	raw, _ := json.Marshal(payload)
	toolCall := newRunningToolCall(qs.ToolUseID, "AskUserQuestion", "tool_use", raw)
	if toolCall.Meta == nil {
		toolCall.Meta = map[string]any{}
	}
	toolCall.Meta["toolUseId"] = qs.ToolUseID
	toolCall.Meta["questions"] = questions
	if qs.ParentToolUseID != nil && strings.TrimSpace(*qs.ParentToolUseID) != "" {
		toolCall.Meta["parentToolUseId"] = strings.TrimSpace(*qs.ParentToolUseID)
	}
	return toolCall
}

func newRunningToolCall(callID, name, rawType string, input json.RawMessage) types.ToolCall {
	title, meta, locations, content := summarizeToolCall(name, input)
	return types.ToolCall{
		CallID:    callID,
		Title:     title,
		Status:    "running",
		Kind:      mapToolKind(name),
		Locations: locations,
		Content:   content,
		RawType:   rawType,
		Meta:      meta,
	}
}

func subagentMetaFromPartial(msg claudeagent.PartialAssistantMessage) subagentMeta {
	meta := subagentMeta{}
	if msg.ParentToolUseID != nil {
		meta.ParentToolUseID = strings.TrimSpace(*msg.ParentToolUseID)
	}
	return meta
}

func subagentMetaFromAssistant(msg claudeagent.AssistantMessage) subagentMeta {
	meta := subagentMeta{
		SubagentType:    strings.TrimSpace(msg.SubagentType),
		TaskDescription: strings.TrimSpace(msg.TaskDescription),
	}
	if msg.ParentToolUseID != nil {
		meta.ParentToolUseID = strings.TrimSpace(*msg.ParentToolUseID)
	}
	return meta
}

func subagentMetaFromToolProgress(msg claudeagent.ToolProgressMessage) subagentMeta {
	meta := subagentMeta{}
	if msg.ParentToolUseID != nil {
		meta.ParentToolUseID = strings.TrimSpace(*msg.ParentToolUseID)
	}
	if msg.TaskID != nil {
		meta.TaskID = strings.TrimSpace(*msg.TaskID)
	}
	return meta
}

func (m subagentMeta) hasSubagentRef() bool {
	return strings.TrimSpace(m.ParentToolUseID) != "" || strings.TrimSpace(m.TaskID) != ""
}

func (m subagentMeta) toMap() map[string]any {
	out := map[string]any{}
	if value := strings.TrimSpace(m.ParentToolUseID); value != "" {
		out["parentToolUseId"] = value
	}
	if value := strings.TrimSpace(m.TaskID); value != "" {
		out["taskId"] = value
	}
	if value := strings.TrimSpace(m.SubagentType); value != "" {
		out["subagentType"] = value
	}
	if value := strings.TrimSpace(m.TaskDescription); value != "" {
		out["taskDescription"] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func compactBoundarySummary(msg claudeagent.CompactBoundaryMessage) string {
	parts := make([]string, 0, 2)
	if trigger := strings.TrimSpace(msg.CompactMetadata.Trigger); trigger != "" {
		parts = append(parts, "trigger: "+trigger)
	}
	if msg.CompactMetadata.PreTokens > 0 {
		parts = append(parts, fmt.Sprintf("tokens before compact: %d", msg.CompactMetadata.PreTokens))
	}
	return strings.Join(parts, "\n")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func boolPtrValue(value *bool) any {
	if value == nil {
		return nil
	}
	return *value
}
