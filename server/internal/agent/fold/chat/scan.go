package chat

import (
	"strings"

	"mindfs/server/internal/agent/fold"
)

// Wire shapes this adapter knows. Everything else (`system`, `user`, plain
// assistant text, unknown blocks) carries no foldable tool result and is
// skipped; it must survive the splice byte-for-byte.
const (
	roleAssistant = "assistant"
	roleTool      = "tool"
)

const inputSummaryLimit = 120

type scanRequest struct {
	historyEnd int
	model      string
	messages   []scanMessage
}

type scanMessage struct {
	role         string
	toolCallID   string
	content      fold.Span
	contentText  bool
	contentArray bool
	contentTexts []fold.Span
	calls        []scanCall
	blocks       []fold.Block
}

type scanCall struct {
	span      fold.Span
	id        string
	name      string
	arguments fold.Span
}

// scanWireRequest validates the request envelope and reads only the fields this
// adapter folds. A malformed messages array is an error: forwarding it unchanged
// is safer than guessing where the tool results are.
func scanWireRequest(body []byte) (*scanRequest, error) {
	open := fold.ScanSkipSpace(body, 0)
	if open >= len(body) || body[open] != '{' {
		return nil, fold.ErrScanMalformed
	}
	req := &scanRequest{}
	hasMessages := false
	err := fold.ScanEachMember(body, open, func(key []byte, vs, ve int) (bool, error) {
		switch {
		case fold.MemberKeyIs(key, "model"):
			if vs < ve && body[vs] == '"' {
				value, err := fold.JSONStringAt(body, vs, ve)
				if err != nil {
					return false, err
				}
				req.model = value
			}
		case fold.MemberKeyIs(key, "messages"):
			if vs >= ve || body[vs] != '[' {
				return false, fold.ErrScanMalformed
			}
			hasMessages = true
			req.historyEnd = ve - 1
			if err := fold.ScanEachElement(body, vs, func(ms, me int) error {
				if ms >= me || body[ms] != '{' {
					// Unknown element shape: keep it in wire order as a skipped
					// message, so tool results inside it cannot close a round.
					req.messages = append(req.messages, scanMessage{
						blocks: []fold.Block{{Span: fold.Span{Start: ms, End: me}, NonText: true}},
					})
					return nil
				}
				msg, err := scanMessagePayload(body, ms, me)
				if err != nil {
					return err
				}
				req.messages = append(req.messages, msg)
				return nil
			}); err != nil {
				return false, err
			}
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if !hasMessages {
		return nil, fold.ErrScanMalformed
	}
	return req, nil
}

func scanMessagePayload(body []byte, open, end int) (scanMessage, error) {
	_ = end
	var msg scanMessage
	err := fold.ScanEachMember(body, open, func(key []byte, vs, ve int) (bool, error) {
		switch {
		case fold.MemberKeyIs(key, "role"):
			if vs < ve && body[vs] == '"' {
				value, err := fold.JSONStringAt(body, vs, ve)
				if err != nil {
					return false, err
				}
				msg.role = value
			}
		case fold.MemberKeyIs(key, "tool_call_id"):
			if vs < ve && body[vs] == '"' {
				value, err := fold.JSONStringAt(body, vs, ve)
				if err != nil {
					return false, err
				}
				msg.toolCallID = value
			}
		case fold.MemberKeyIs(key, "content"):
			switch {
			case vs < ve && body[vs] == '"':
				msg.content = fold.Span{Start: vs, End: ve}
				msg.contentText = true
				msg.blocks = append(msg.blocks, fold.Block{Span: msg.content})
			case vs < ve && body[vs] == '[':
				msg.contentArray = true
				_ = fold.ScanEachElement(body, vs, func(bs, be int) error {
					if bs >= be || body[bs] != '{' {
						if bs < be {
							msg.blocks = append(msg.blocks, fold.Block{Span: fold.Span{Start: bs, End: be}, NonText: true})
						}
						return nil
					}
					var typ string
					var text fold.Span
					err := fold.ScanEachMember(body, bs, func(bkey []byte, bvs, bve int) (bool, error) {
						switch {
						case fold.MemberKeyIs(bkey, "type"):
							if value, err := fold.JSONStringAt(body, bvs, bve); err == nil {
								typ = value
							}
						case fold.MemberKeyIs(bkey, "text"):
							if bvs < bve && body[bvs] == '"' {
								text = fold.Span{Start: bvs, End: bve}
							}
						}
						return false, nil
					})
					if err == nil && text.Valid() && (typ == "text" || typ == "input_text" || typ == "output_text") {
						msg.contentTexts = append(msg.contentTexts, text)
						msg.blocks = append(msg.blocks, fold.Block{Span: text})
					} else {
						msg.blocks = append(msg.blocks, fold.Block{Span: fold.Span{Start: bs, End: be}, NonText: true})
					}
					return nil
				})
			case vs < ve && string(body[vs:ve]) == "null":
				// No message content: assistant tool-call messages carry null.
			case vs < ve:
				msg.blocks = append(msg.blocks, fold.Block{Span: fold.Span{Start: vs, End: ve}, NonText: true})
			}
		case fold.MemberKeyIs(key, "tool_calls"):
			if vs >= ve || body[vs] != '[' {
				return false, nil
			}
			if err := fold.ScanEachElement(body, vs, func(cs, ce int) error {
				if cs >= ce || body[cs] != '{' {
					return nil
				}
				call, err := scanCallPayload(body, cs, ce)
				if err != nil {
					return err
				}
				if call.id != "" {
					msg.calls = append(msg.calls, call)
				}
				if call.arguments.Valid() && body[call.arguments.Start] == '"' {
					if _, err := fold.JSONStringAt(body, call.arguments.Start, call.arguments.End); err == nil {
						msg.blocks = append(msg.blocks, fold.Block{Span: call.arguments})
					} else if call.span.Valid() {
						msg.blocks = append(msg.blocks, fold.Block{Span: call.span, NonText: true})
					}
				} else if call.span.Valid() {
					msg.blocks = append(msg.blocks, fold.Block{Span: call.span, NonText: true})
				}
				return nil
			}); err != nil {
				return false, err
			}
		}
		return false, nil
	})
	return msg, err
}

func scanCallPayload(body []byte, open, end int) (scanCall, error) {
	call := scanCall{span: fold.Span{Start: open, End: end}}
	err := fold.ScanEachMember(body, open, func(key []byte, vs, ve int) (bool, error) {
		switch {
		case fold.MemberKeyIs(key, "id"):
			if vs < ve && body[vs] == '"' {
				value, err := fold.JSONStringAt(body, vs, ve)
				if err != nil {
					return false, err
				}
				call.id = value
			}
		case fold.MemberKeyIs(key, "function"):
			if vs >= ve || body[vs] != '{' {
				return false, nil
			}
			if err := fold.ScanEachMember(body, vs, func(fkey []byte, fvs, fve int) (bool, error) {
				switch {
				case fold.MemberKeyIs(fkey, "name"):
					if fvs < fve && body[fvs] == '"' {
						value, err := fold.JSONStringAt(body, fvs, fve)
						if err != nil {
							return false, err
						}
						call.name = value
					}
				case fold.MemberKeyIs(fkey, "arguments"):
					if fvs < fve && body[fvs] == '"' {
						call.arguments = fold.Span{Start: fvs, End: fve}
					}
				}
				return false, nil
			}); err != nil {
				return false, err
			}
		}
		return false, nil
	})
	return call, err
}

// conversation turns the scanned messages into rounds in wire order. One
// assistant message with tool calls is one round; a round stays open until a
// tool message answers every call in it, and an open round is represented by
// zero results so the planner never touches a call the model is waiting on.
func conversation(body []byte, req *scanRequest) *fold.Conversation {
	conv := &fold.Conversation{
		Model: req.model, HistoryEnd: req.historyEnd,
		Estimated: fold.EstimateByteTokens(body),
	}
	type roundState struct {
		results []fold.Result
		filled  []bool
		pending int
	}
	type callRef struct {
		round  int
		result int
	}
	rounds := make([]*roundState, 0)
	byCall := make(map[string]callRef)

	for _, msg := range req.messages {
		conv.Blocks = append(conv.Blocks, msg.blocks...)
		switch msg.role {
		case roleAssistant:
			if len(msg.calls) == 0 {
				continue
			}
			round := &roundState{}
			for _, call := range msg.calls {
				round.results = append(round.results, fold.Result{
					CallID:       call.id,
					ToolName:     call.name,
					InputSummary: summarizeArguments(body, call.arguments),
					ToolInput:    fold.ParseToolInputArguments(body, call.arguments),
				})
				round.filled = append(round.filled, false)
				round.pending++
			}
			rounds = append(rounds, round)
			index := len(rounds) - 1
			for slot, call := range msg.calls {
				if _, exists := byCall[call.id]; !exists {
					byCall[call.id] = callRef{round: index, result: slot}
				}
			}
		case "user":
			var parts []string
			if msg.contentText && msg.content.Valid() {
				if value, err := fold.JSONStringAt(body, msg.content.Start, msg.content.End); err == nil && strings.TrimSpace(value) != "" {
					parts = append(parts, value)
				}
			}
			for _, span := range msg.contentTexts {
				if value, err := fold.JSONStringAt(body, span.Start, span.End); err == nil && strings.TrimSpace(value) != "" {
					parts = append(parts, value)
				}
			}
			if len(parts) > 0 {
				conv.LastUserText = strings.Join(parts, "\n")
			}
		case roleTool:
			if msg.toolCallID == "" {
				continue
			}
			ref, ok := byCall[msg.toolCallID]
			if !ok {
				continue
			}
			round := rounds[ref.round]
			if round.filled[ref.result] {
				continue
			}
			result := &round.results[ref.result]
			if msg.contentText && msg.content.Valid() {
				result.Parts = []fold.Span{msg.content}
				result.Bytes = msg.content.End - msg.content.Start
				result.Tokens = fold.EstimateByteTokens(body[msg.content.Start:msg.content.End])
			} else {
				// Array content (images/documents) or a missing body: the result
				// still closes the round, but it is never rewritten.
				result.NonText = true
			}
			round.filled[ref.result] = true
			round.pending--
		}
	}

	for _, round := range rounds {
		if round.pending > 0 {
			conv.Rounds = append(conv.Rounds, fold.Round{})
			continue
		}
		conv.Rounds = append(conv.Rounds, fold.Round{Results: round.results})
	}
	return conv
}

// summarizeArguments decodes the JSON-encoded arguments string into the short
// input summary a pointer card shows. It is card metadata only.
func summarizeArguments(body []byte, span fold.Span) string {
	if !span.Valid() || body[span.Start] != '"' {
		return ""
	}
	decoded, err := fold.JSONStringAt(body, span.Start, span.End)
	if err != nil {
		return ""
	}
	raw := []byte(decoded)
	if len(raw) > 0 && raw[0] == '{' {
		return fold.SummarizeToolInput(raw, fold.Span{Start: 0, End: len(raw)})
	}
	runes := []rune(decoded)
	if len(runes) > inputSummaryLimit {
		return string(runes[:inputSummaryLimit])
	}
	return decoded
}
