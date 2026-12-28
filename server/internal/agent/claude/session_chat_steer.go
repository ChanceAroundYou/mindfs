package claude

import (
	"context"
	"strings"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
	types "mindfs/server/internal/agent/types"
)

type chatSteerTicket struct {
	waiter    chan error
	gen       uint64
	turnCtx   context.Context
	ctx       context.Context
	sessionID string
	tools     map[string]struct{}
	text      string
	result    chan types.SteerReceipt
}

func (s *session) rejectChatSteerLocked() {
	if s.chatTicket != nil {
		s.chatTicket.result <- types.SteerReceiptRejected
		s.chatTicket = nil
	}
}

func (s *session) invalidateChatSteer() {
	s.turnMu.Lock()
	s.rejectChatSteerLocked()
	s.chatTurnReady = false
	s.chatTurnCtx = nil
	s.chatTurnID = ""
	s.turnMu.Unlock()
}

func (s *session) ChatSteerTarget() (string, func(context.Context, string) (types.SteerReceipt, error)) {
	if s == nil || s.stream == nil {
		return "", nil
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if len(s.turns) == 0 || !s.chatTurnReady || s.turnInterrupted || s.chatTurnID == "" || s.chatTurnCtx == nil || s.chatTurnCtx.Err() != nil || s.chatTicket != nil || s.chatQuestions > 0 {
		return "", nil
	}
	sessionID := s.SessionID()
	if sessionID == "" {
		return "", nil
	}
	s.pendingToolMu.Lock()
	tools := make(map[string]struct{})
	for id, call := range s.pendingToolCalls {
		if call.Kind == types.ToolKindAskUser {
			s.pendingToolMu.Unlock()
			return "", nil
		}
		if s.pendingToolGen[id] == s.turnGen && stringMeta(call.Meta, "parentToolUseId") == "" {
			tools[id] = struct{}{}
		}
	}
	s.pendingToolMu.Unlock()
	if len(tools) == 0 {
		return "", nil
	}
	used := false
	waiter, gen, turnCtx, id := s.turns[0], s.turnGen, s.chatTurnCtx, s.chatTurnID
	return id, func(ctx context.Context, text string) (types.SteerReceipt, error) {
		text = strings.TrimSpace(text)
		if text == "" || ctx.Err() != nil {
			return types.SteerReceiptRejected, nil
		}
		s.turnMu.Lock()
		if used || len(s.turns) == 0 || s.turns[0] != waiter || s.turnGen != gen || s.chatTurnCtx != turnCtx || turnCtx.Err() != nil || !s.chatTurnReady || s.turnInterrupted || s.chatTicket != nil || s.chatQuestions > 0 || s.SessionID() != sessionID {
			s.turnMu.Unlock()
			return types.SteerReceiptRejected, nil
		}
		s.pendingToolMu.Lock()
		active := make(map[string]struct{})
		for toolID, call := range s.pendingToolCalls {
			if call.Kind == types.ToolKindAskUser {
				clear(active)
				break
			}
			if _, ok := tools[toolID]; ok && s.pendingToolGen[toolID] == gen {
				active[toolID] = struct{}{}
			}
		}
		s.pendingToolMu.Unlock()
		if len(active) == 0 {
			s.turnMu.Unlock()
			return types.SteerReceiptRejected, nil
		}
		used = true
		ticket := &chatSteerTicket{waiter: waiter, gen: gen, turnCtx: turnCtx, ctx: ctx, sessionID: sessionID, tools: active, text: text, result: make(chan types.SteerReceipt, 1)}
		s.chatTicket = ticket
		s.turnMu.Unlock()
		select {
		case result := <-ticket.result:
			return result, nil
		case <-ctx.Done():
		case <-turnCtx.Done():
		}
		s.turnMu.Lock()
		if s.chatTicket == ticket {
			s.chatTicket = nil
			s.turnMu.Unlock()
			return types.SteerReceiptRejected, nil
		}
		s.turnMu.Unlock()
		return <-ticket.result, nil
	}
}

func (s *session) handleChatSteerBatch(ctx context.Context, input claudeagent.HookInput) (claudeagent.HookResult, error) {
	result := claudeagent.HookResult{Continue: true}
	batch, ok := input.(claudeagent.PostToolBatchInput)
	if !ok || ctx.Err() != nil {
		return result, nil
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	ticket := s.chatTicket
	if ticket == nil || len(s.turns) == 0 || s.turns[0] != ticket.waiter || s.turnGen != ticket.gen || s.turnInterrupted || s.chatQuestions > 0 || !s.chatTurnReady || ticket.turnCtx.Err() != nil || ticket.ctx.Err() != nil || batch.SessionID != ticket.sessionID || batch.AgentID != "" || s.SessionID() != ticket.sessionID {
		return result, nil
	}
	for _, call := range batch.ToolCalls {
		if _, ok := ticket.tools[call.ToolUseID]; ok {
			result.AdditionalContext = "Additional instruction from the user (subject to the existing instructions and permissions):\n" + ticket.text
			s.chatTicket = nil
			ticket.result <- types.SteerReceiptSent
			break
		}
	}
	return result, nil
}
