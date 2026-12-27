package claude

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

type claudeStreamBlock struct{ id, text string }
type claudeStreamMessage struct {
	blocks map[int]map[deltaType]*claudeStreamBlock
}

// take consumes display blocks in wire order. Final assistant frames can each
// contain one block even when the partial stream used multiple block indexes.
func (m *claudeStreamMessage) take(kind deltaType) *claudeStreamBlock {
	if m == nil {
		return nil
	}
	first := -1
	for index, kinds := range m.blocks {
		if len(kinds) > 0 && (first < 0 || index < first) {
			first = index
		}
	}
	if first < 0 {
		return nil
	}
	block := m.blocks[first][kind]
	if block == nil {
		return nil
	}
	delete(m.blocks[first], kind)
	if len(m.blocks[first]) == 0 {
		delete(m.blocks, first)
	}
	return block
}

type claudeStreamLane struct {
	pending []*claudeStreamMessage
}

func (s *session) recordPartial(raw json.RawMessage, meta subagentMeta, text, thinking string) string {
	var event struct {
		Type  string `json:"type"`
		Index int    `json:"index"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return ""
	}
	if s.streamLanes == nil {
		s.streamLanes = make(map[string]*claudeStreamLane)
	}
	key := meta.ParentToolUseID
	lane := s.streamLanes[key]
	if lane == nil {
		lane = &claudeStreamLane{}
		s.streamLanes[key] = lane
	}
	if event.Type == "message_start" {
		lane.pending = append(lane.pending, &claudeStreamMessage{blocks: make(map[int]map[deltaType]*claudeStreamBlock)})
		return ""
	}
	if text == "" && thinking == "" {
		return ""
	}
	if len(lane.pending) == 0 {
		lane.pending = append(lane.pending, &claudeStreamMessage{blocks: make(map[int]map[deltaType]*claudeStreamBlock)})
	}
	current := lane.pending[len(lane.pending)-1]
	if current.blocks[event.Index] == nil {
		current.blocks[event.Index] = make(map[deltaType]*claudeStreamBlock)
	}
	for kind, delta := range map[deltaType]string{deltaTypeText: text, deltaTypeThinking: thinking} {
		if delta == "" {
			continue
		}
		block := current.blocks[event.Index][kind]
		if block == nil {
			s.streamSeq++
			block = &claudeStreamBlock{id: fmt.Sprintf("claude-stream-%d", s.streamSeq)}
			current.blocks[event.Index][kind] = block
		}
		block.text += delta
	}
	if block := current.blocks[event.Index][deltaTypeText]; block != nil {
		return block.id
	}
	return ""
}

func (s *session) handlePartialAssistantMessage(rawEvent json.RawMessage, meta subagentMeta) {
	if contextTokens := contextTokensFromPartialEvent(rawEvent); contextTokens > 0 {
		s.mu.Lock()
		s.context.TotalTokens = contextTokens
		s.mu.Unlock()
	}
	textDelta, thinkingDelta := extractDeltas(rawEvent)
	var boundary struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(rawEvent, &boundary)
	if boundary.Type == "message_start" || boundary.Type == "content_block_start" {
		s.flushAllDeltas()
	}
	meta.ItemID = s.recordPartial(rawEvent, meta, textDelta, thinkingDelta)
	if textDelta == "" && thinkingDelta == "" && len(rawEvent) > 0 && !isKnownNonDisplayPartialEvent(rawEvent) {
		log.Printf("[agent/claude] output.unhandled.partial session=%s raw=%s", s.sessionKey, truncateRaw(rawEvent))
	}
	if meta.hasSubagentRef() {
		s.flushAllDeltas()
		if thinkingDelta != "" {
			s.emitThoughtChunkWithMeta(thinkingDelta, meta)
		}
		if textDelta != "" {
			s.emitMessageChunkWithMeta(textDelta, meta)
		}
		return
	}
	// Thinking and visible text are rendered in separate UI lanes, so flush the
	// other lane before appending to the current one.
	if thinkingDelta != "" {
		s.flushDelta(deltaTypeText)
		s.appendDelta(deltaTypeThinking, thinkingDelta)
	}
	if textDelta != "" {
		s.flushDelta(deltaTypeThinking)
		if s.pendingTextItem != "" && s.pendingTextItem != meta.ItemID {
			s.flushDelta(deltaTypeText)
		}
		s.pendingTextItem = meta.ItemID
		s.appendDelta(deltaTypeText, textDelta)
	}
}

func (s *session) pendingBuilder(kind deltaType) *strings.Builder {
	if kind == deltaTypeThinking {
		return &s.pendingThinking
	}
	return &s.pendingText
}

func (s *session) flushAllDeltas() {
	s.flushDelta(deltaTypeText)
	s.flushDelta(deltaTypeThinking)
}

func (s *session) flushDelta(kind deltaType) {
	pending := s.pendingBuilder(kind)
	if pending.Len() == 0 {
		return
	}
	delta := pending.String()
	pending.Reset()
	if kind == deltaTypeThinking {
		s.emitThoughtChunk(delta)
		return
	}
	s.sawDelta = true
	itemID := s.pendingTextItem
	s.pendingTextItem = ""
	s.emitMessageChunkWithMeta(delta, subagentMeta{ItemID: itemID})
}

func (s *session) appendDelta(kind deltaType, delta string) {
	if delta == "" {
		return
	}
	pending := s.pendingBuilder(kind)
	pending.WriteString(delta)
	// Coalesce token-level fragments into readable chunks while keeping streaming feel.
	if pending.Len() >= chunkFlushThreshold || strings.ContainsAny(delta, "\n.!?;:") {
		s.flushDelta(kind)
	}
}

func (s *session) emitThoughtChunk(content string) {
	s.emitThoughtChunkWithMeta(content, subagentMeta{})
}

func (s *session) emitThoughtChunkWithMeta(content string, meta subagentMeta) {
	s.emit(types.Event{
		Type:      types.EventTypeThoughtChunk,
		SessionID: s.SessionID(),
		Data: types.ThoughtChunk{
			Content:         content,
			ParentToolUseID: meta.ParentToolUseID,
			TaskID:          meta.TaskID,
			SubagentType:    meta.SubagentType,
			TaskDescription: meta.TaskDescription,
		},
	})
}

func (s *session) handleAssistantMessage(msg claudeagent.AssistantMessage) {
	meta := subagentMetaFromAssistant(msg)
	// 补上 agent 侧桥梁键：AssistantMessage.UUID 是这条消息在转录里的 uuid，
	// 导入器重放同一条时读回的就是它。SDK 一直带着这个字段，只是此前从未读取 ——
	// 于是 live 写的助手行没有 agent_id、import 写的那行有，两个写入者永远对不上。
	meta.MessageID = strings.TrimSpace(msg.UUID)
	if meta.MessageID != "" {
		key := meta.ParentToolUseID + "\x00" + meta.MessageID
		if s.seenFinals == nil {
			s.seenFinals = make(map[string]bool)
		}
		if s.seenFinals[key] {
			return
		}
		s.seenFinals[key] = true
	}
	var streamed *claudeStreamMessage
	lane := s.streamLanes[meta.ParentToolUseID]
	if lane != nil && len(lane.pending) > 0 {
		streamed = lane.pending[0]
	}
	for _, block := range msg.Message.Content {
		switch block.Type {
		case "text":
			content := block.Text
			prior := streamed.take(deltaTypeText)
			if prior != nil && prior.text != "" {
				meta.ItemID = prior.id
				if !strings.HasPrefix(content, prior.text) {
					if !meta.hasSubagentRef() {
						s.turnText.correctSuffix(prior.text, content)
					}
					s.emit(types.Event{Type: types.EventTypeMessageCorrection, SessionID: s.SessionID(), Data: types.MessageCorrection{ItemID: prior.id, Previous: prior.text, Content: content, ParentToolUseID: meta.ParentToolUseID, TaskID: meta.TaskID}})
					continue
				}
				content = strings.TrimPrefix(content, prior.text)
			} else {
				meta.ItemID = ""
			}
			if content != "" {
				s.emitMessageChunkWithMeta(content, meta)
			}
		case "thinking":
			content := block.Text
			prior := streamed.take(deltaTypeThinking)
			if prior != nil && prior.text != "" {
				if !strings.HasPrefix(content, prior.text) {
					continue
				}
				content = strings.TrimPrefix(content, prior.text)
			}
			if content != "" {
				s.emitThoughtChunkWithMeta(content, meta)
			}
		case "tool_use":
			if strings.EqualFold(block.Name, "Agent") || strings.EqualFold(block.Name, "Task") {
				var input struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(block.Input, &input) == nil {
					s.rememberSubagentSelector(block.ID, input.Model)
				}
			}
			// tool_use is the structured tool invocation request. Its completion
			// arrives later as UserMessage + ToolUseResult.
			s.logRawToolCallBlock(block)
			toolCall := newRunningToolCall(block.ID, block.Name, block.Type, block.Input)
			toolCall.Meta = mergeToolCallMeta(toolCall.Meta, meta.toMap())
			if isTaskListToolName(block.Name) {
				toolCall.Meta = mergeToolCallMeta(toolCall.Meta, map[string]any{
					"taskTool":  canonicalTaskListToolName(block.Name),
					"toolUseId": block.ID,
				})
				s.trackPendingToolCall(toolCall)
				continue
			}
			if toolCall.Kind == types.ToolKindAskUser {
				s.showAskUser(toolCall)
				continue
			}
			s.trackPendingToolCall(toolCall)
			s.emit(types.Event{
				Type:      types.EventTypeToolCall,
				SessionID: s.SessionID(),
				Data:      toolCall,
			})
		}
	}
	if streamed != nil && len(streamed.blocks) == 0 {
		lane.pending = lane.pending[1:]
	}
}

func (s *session) handleStreamEvent(msg claudeagent.StreamEvent) {
	if msg.Delta != "" {
		itemID := s.recordPartial(json.RawMessage(`{"type":"content_block_delta","index":0}`), subagentMeta{}, msg.Delta, "")
		s.flushAllDeltas()
		s.emitMessageChunkWithMeta(msg.Delta, subagentMeta{ItemID: itemID})
		return
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	s.handlePartialAssistantMessage(raw, subagentMeta{})
}
