package claude

import (
	"context"
	"strings"
	"testing"
	"time"

	sdk "github.com/roasbeef/claude-agent-sdk-go"
	types "mindfs/server/internal/agent/types"
)

func chatSteerFixture(t *testing.T) (*session, chan error) {
	t.Helper()
	s, _ := newSteerTestSession(t)
	s.sessionID = "native-session"
	waiter := make(chan error, 1)
	s.enqueueChatTurn(waiter, types.WithPromptTurnID(context.Background(), "prompt-1"))
	s.turnMu.Lock()
	s.chatTurnReady = true
	s.turnMu.Unlock()
	s.trackPendingToolCall(types.ToolCall{CallID: "tool-1"})
	return s, waiter
}
func waitChatTicket(t *testing.T, s *session) {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		s.turnMu.Lock()
		ready := s.chatTicket != nil
		s.turnMu.Unlock()
		if ready {
			return
		}
		select {
		case <-deadline:
			t.Fatal("ticket was not registered")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}
func chatBatch(s *session, sessionID, agentID, toolID string) sdk.HookResult {
	result, _ := s.handleChatSteerBatch(context.Background(), sdk.PostToolBatchInput{BaseHookInput: sdk.BaseHookInput{SessionID: sessionID, AgentID: agentID}, ToolCalls: []sdk.PostToolBatchToolCall{{ToolUseID: toolID}}})
	return result
}
func TestChatSteerBatchClaimsOnlyMatchingRootOnce(t *testing.T) {
	s, _ := chatSteerFixture(t)
	id, target := s.ChatSteerTarget()
	if id != "prompt-1" || target == nil {
		t.Fatal("missing target")
	}
	done := make(chan types.SteerReceipt, 1)
	go func() {
		receipt, err := target(context.Background(), "instruction")
		if err != nil {
			t.Error(err)
		}
		done <- receipt
	}()
	waitChatTicket(t, s)
	for _, tc := range [][3]string{{"other", "", "tool-1"}, {"native-session", "child", "tool-1"}, {"native-session", "", "other"}} {
		if got := chatBatch(s, tc[0], tc[1], tc[2]); got.AdditionalContext != "" {
			t.Fatalf("unexpected claim: %+v", got)
		}
	}
	s.popPendingToolCall("tool-1") // hook can follow the tool result
	got := chatBatch(s, "native-session", "", "tool-1")
	if !strings.Contains(got.AdditionalContext, "instruction") || !strings.Contains(got.AdditionalContext, "user") {
		t.Fatalf("context = %q", got.AdditionalContext)
	}
	if receipt := <-done; receipt != types.SteerReceiptSent {
		t.Fatalf("receipt = %s", receipt)
	}
	if got := chatBatch(s, "native-session", "", "tool-1"); got.AdditionalContext != "" {
		t.Fatal("duplicate claim")
	}
}
func TestChatSteerInvalidationAndCrossTurn(t *testing.T) {
	for _, action := range []string{"cancel", "complete", "question", "context"} {
		t.Run(action, func(t *testing.T) {
			s, _ := chatSteerFixture(t)
			_, target := s.ChatSteerTarget()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan types.SteerReceipt, 1)
			go func() { receipt, _ := target(ctx, "instruction"); done <- receipt }()
			waitChatTicket(t, s)
			switch action {
			case "cancel":
				s.invalidateChatSteer()
			case "complete":
				s.completeTurn(nil)
			case "question":
				s.trackPendingToolCall(types.ToolCall{CallID: "ask", Kind: types.ToolKindAskUser})
			case "context":
				cancel()
			}
			if got := chatBatch(s, "native-session", "", "tool-1"); got.AdditionalContext != "" {
				t.Fatal("claimed invalid ticket")
			}
			select {
			case receipt := <-done:
				if receipt != types.SteerReceiptRejected {
					t.Fatalf("receipt = %s", receipt)
				}
			case <-time.After(time.Second):
				t.Fatal("blocked")
			}
		})
	}
	s, waiter := chatSteerFixture(t)
	_, target := s.ChatSteerTarget()
	s.dequeueTurn(waiter)
	next := make(chan error, 1)
	s.enqueueChatTurn(next, types.WithPromptTurnID(context.Background(), "prompt-2"))
	s.turnMu.Lock()
	s.chatTurnReady = true
	s.turnMu.Unlock()
	if id, _ := s.ChatSteerTarget(); id != "" {
		t.Fatal("old tool eligible in new turn")
	}
	if receipt, _ := target(context.Background(), "old"); receipt != types.SteerReceiptRejected {
		t.Fatal("old target accepted")
	}
}

func TestChatSteerOnlyUsesToolsStillActiveAtRegistration(t *testing.T) {
	s, _ := chatSteerFixture(t)
	s.trackPendingToolCall(types.ToolCall{CallID: "tool-2"})
	_, target := s.ChatSteerTarget()
	s.popPendingToolCall("tool-1")
	done := make(chan types.SteerReceipt, 1)
	go func() { receipt, _ := target(context.Background(), "instruction"); done <- receipt }()
	waitChatTicket(t, s)
	if got := chatBatch(s, "native-session", "", "tool-1"); got.AdditionalContext != "" {
		t.Fatal("matched tool already finished before registration")
	}
	if got := chatBatch(s, "native-session", "", "tool-2"); got.AdditionalContext == "" {
		t.Fatal("did not match active tool")
	}
	if got := <-done; got != types.SteerReceiptSent {
		t.Fatalf("receipt = %s", got)
	}
}
