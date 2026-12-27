package api

import (
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/notify"
)

// Corrections have their own cursor. Never rewrite an already delivered event.
// Summary and TurnExcerpt cover only the text after the last tool/thought.
func correctReplySummary(state *SessionPendingState, c agenttypes.MessageCorrection) {
	start := len(state.ReplyingList) - 1
	for start > 0 && !isAuxiliarySummaryBoundary(state.ReplyingList[start-1].Type) {
		start--
	}
	var text agenttypes.MessageText
	for _, e := range state.ReplyingList[start:] {
		switch v := e.Data.(type) {
		case agenttypes.MessageChunk:
			text.Append(v)
		case agenttypes.MessageCorrection:
			text.Correct(v)
		}
	}
	corrected := text.String()
	if start == 0 {
		corrected = c.TurnContent
	} else if !strings.HasSuffix(c.TurnContent, corrected) {
		// An item straddled a boundary, or the start of the replay was trimmed.
		corrected = c.Content
	}
	state.Summary = lastRunes(corrected, notify.BodyMaxRunes)
	state.TurnExcerpt = appendTurnExcerpt("", corrected)
}

// updateReplySummaryLocked 维护「本轮最后一段文本」：Summary 保留末尾 1000 字供
// 通知/预览；TurnExcerpt 保留同一段完整文本供 Router 结算，合并只改存储形状，
// 不能改变它逐片累积的语义。
func updateReplySummaryLocked(state *SessionPendingState, event StreamEvent) {
	if event.Type == "message_chunk" {
		if chunk, ok := event.Data.(agenttypes.MessageChunk); ok {
			state.Summary = lastRunes(state.Summary+chunk.Content, notify.BodyMaxRunes)
			state.TurnExcerpt = appendTurnExcerpt(state.TurnExcerpt, chunk.Content)
		}
	} else if c, ok := event.Data.(agenttypes.MessageCorrection); ok && event.Type == string(agenttypes.EventTypeMessageCorrection) {
		correctReplySummary(state, c)
	} else if isAuxiliarySummaryBoundary(event.Type) {
		state.Summary = ""
		state.TurnExcerpt = ""
	}
}
