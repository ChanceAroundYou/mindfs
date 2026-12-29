package api

import (
	agenttypes "mindfs/server/internal/agent/types"
	"unicode/utf16"
)

// observeSteerAnchor runs under the hub lock before the event enters replay.
func (state *SessionPendingState) observeSteerAnchor(event StreamEvent) {
	if state.steerAnchorTurn != state.MindFSID {
		state.steerAnchorTurn = state.MindFSID
		state.steerLastTool = ""
		state.steerSeenTools = make(map[string]bool)
		state.steerAnchorKind = ""
		state.steerAnchorOffset = 0
		state.steerTextOffset = 0
		state.steerThoughtOffset = 0
	}
	if event.Type == string(agenttypes.EventTypeToolCall) && !activityChildOwned(event.Data) {
		if tool, ok := event.Data.(agenttypes.ToolCall); ok && tool.CallID != "" && !state.steerSeenTools[tool.CallID] {
			state.steerLastTool = tool.CallID
			if state.steerSeenTools == nil {
				state.steerSeenTools = make(map[string]bool)
			}
			state.steerSeenTools[tool.CallID] = true
			state.steerAnchorKind = ""
			state.steerAnchorOffset = 0
			state.steerTextOffset = 0
			state.steerThoughtOffset = 0
		}
	}
	var anchorKind, anchorContent string
	switch data := event.Data.(type) {
	case agenttypes.MessageChunk:
		if event.Type == string(agenttypes.EventTypeMessageChunk) && !activityChildOwned(data) {
			anchorKind, anchorContent = "assistant_text", data.Content
		}
	case agenttypes.ThoughtChunk:
		if event.Type == string(agenttypes.EventTypeThoughtChunk) && !activityChildOwned(data) {
			anchorKind, anchorContent = "thought", data.Content
		}
	}
	if anchorKind != "" && anchorContent != "" {
		state.steerAnchorKind = anchorKind
		if anchorKind == "assistant_text" {
			state.steerTextOffset += len(utf16.Encode([]rune(anchorContent)))
			state.steerAnchorOffset = state.steerTextOffset
		} else {
			state.steerThoughtOffset += len(utf16.Encode([]rune(anchorContent)))
			state.steerAnchorOffset = state.steerThoughtOffset
		}
	}
	if correction, ok := event.Data.(agenttypes.MessageCorrection); ok && event.Type == string(agenttypes.EventTypeMessageCorrection) && !activityChildOwned(correction) {
		state.steerTextOffset += len(utf16.Encode([]rune(correction.Content))) - len(utf16.Encode([]rune(correction.Previous)))
		if state.steerTextOffset < 0 {
			state.steerTextOffset = 0
		}
		state.steerAnchorKind = "assistant_text"
		state.steerAnchorOffset = state.steerTextOffset
	}
}
