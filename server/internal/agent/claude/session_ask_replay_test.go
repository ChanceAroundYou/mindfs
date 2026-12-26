package claude

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

const replayAskInput = `{"questions":[{"question":"颜色？","options":[{"label":"红"},{"label":"蓝"}]},{"question":"备注？"}]}`

func replayAskMessage(id string) claudeagent.AssistantMessage {
	var msg claudeagent.AssistantMessage
	msg.Message.Content = []claudeagent.ContentBlock{{Type: "tool_use", Name: "AskUserQuestion", ID: id, Input: json.RawMessage(replayAskInput)}}
	return msg
}

func startReplayAsk(ctx context.Context, s *session, id string) <-chan claudeagent.PermissionResult {
	done := make(chan claudeagent.PermissionResult, 1)
	go func() {
		done <- s.handleCanUseTool(ctx, claudeagent.ToolPermissionRequest{
			ToolName: "AskUserQuestion", Arguments: json.RawMessage(replayAskInput),
			Context: claudeagent.PermissionContext{ToolUseID: id, SessionID: "test"},
		})
	}()
	return done
}

func TestAskUserLiveAnswerSurvivesReplay(t *testing.T) {
	for _, order := range []string{"assistant-first", "permission-first"} {
		t.Run(order, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			s := newAskUserTestSession()
			events := make(chan types.Event, 12)
			s.OnUpdate(func(event types.Event) { events <- event })
			nextEvent := func() types.Event {
				t.Helper()
				select {
				case e := <-events:
					return e
				case <-ctx.Done():
					t.Fatal(ctx.Err())
					return types.Event{}
				}
			}
			if order == "assistant-first" {
				s.dispatchMessage(replayAskMessage("a"))
			}
			done := startReplayAsk(ctx, s, "a")
			initial := nextEvent()
			if initial.Type != types.EventTypeToolCall {
				t.Fatalf("missing question: %#v", initial)
			}
			answer := types.AskUserAnswer{ToolUseID: "a", Answers: map[string]string{"q_0": "蓝", "q_1": "明天"}}
			if err := s.AnswerQuestion(ctx, answer); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 {
				t.Fatalf("before returning success, publish the answer on the original card; got %d events", len(events))
			}
			update := nextEvent()
			call := update.Data.(types.ToolCall)
			if update.Type != types.EventTypeToolUpdate || call.CallID != "a" || !call.IsAnsweredAsk() || call.Meta["answeredAt"] == nil {
				t.Fatalf("answer missing: %#v", update)
			}
			if initial.Data.(types.ToolCall).Meta["answers"] != nil {
				t.Fatal("mutated original stream event")
			}
			questions := call.Meta["questions"].([]types.AskUserQuestionItem)
			answers := call.Meta["answers"].(map[string]string)
			if len(questions) != 2 || questions[0].Options[1].Label != "蓝" || answers["q_0"] != "蓝" || answers["q_1"] != "明天" {
				t.Fatalf("incomplete replay: %#v", call.Meta)
			}
			allow := (<-done).(claudeagent.PermissionAllow)
			if allow.UpdatedInput["answers"].(map[string]string)["颜色？"] != "蓝" {
				t.Fatal("lost Claude answer")
			}
			if order == "permission-first" {
				s.dispatchMessage(replayAskMessage("a"))
			}
			if s.hasPendingToolCall("a") {
				t.Fatal("late assistant message resurrected the first ask")
			}
			next := startReplayAsk(ctx, s, "b")
			if e := nextEvent(); e.Type != types.EventTypeToolCall || e.Data.(types.ToolCall).CallID != "b" {
				t.Fatal(e)
			}
			s.dispatchMessage(claudeagent.ToolProgressMessage{ToolUseID: "a", ToolName: "AskUserQuestion"})
			id := "a"
			for _, parent := range []*string{&id, nil} {
				s.dispatchMessage(claudeagent.UserMessage{ParentToolUseID: parent, ToolUseResult: map[string]any{"answers": map[string]any{"颜色？": "蓝"}}})
			}
			if len(events) != 0 || !s.hasPendingToolCall("b") || !s.HasPendingQuestion() {
				t.Fatal("late first result changed next question")
			}
			s.cancelPendingQuestions(context.Canceled)
			if _, ok := (<-next).(claudeagent.PermissionDeny); !ok {
				t.Fatal("canceled second ask was accepted")
			}
			if e := nextEvent(); e.Data.(types.ToolCall).Status != "failed" || e.Data.(types.ToolCall).CallID != "b" || len(events) != 0 {
				t.Fatal(e)
			}
		})
	}
}

func TestAskUserResultOnlyMapsQuestionTextToIndex(t *testing.T) {
	s := newAskUserTestSession()
	s.dispatchMessage(replayAskMessage("result"))
	id := "result"
	update, ok := s.toolResultUpdate(claudeagent.UserMessage{ParentToolUseID: &id, ToolUseResult: map[string]any{"answers": map[string]any{"颜色？": "蓝", "备注？": "明天"}}})
	if !ok || !update.IsAnsweredAsk() || update.Meta["answers"].(map[string]string)["q_0"] != "蓝" {
		t.Fatalf("lost structured tool answer: %#v", update.Meta)
	}
}

func TestAskUserCanceledDuringRegistrationCannotRevive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s := newAskUserTestSession()
	events := make(chan types.Event, 3)
	s.OnUpdate(func(event types.Event) { events <- event })
	// 暂停在权限回调注册之后、工具卡发出之前。
	s.emitMu.Lock()
	done := startReplayAsk(ctx, s, "canceled")
	if _, err := s.askUserWaiter(ctx, "canceled"); err != nil {
		s.emitMu.Unlock()
		t.Fatal(err)
	}
	s.cancelPendingQuestions(context.Canceled)
	s.emitMu.Unlock()
	select {
	case result := <-done:
		if _, ok := result.(claudeagent.PermissionDeny); !ok {
			t.Fatalf("canceled request was allowed: %#v", result)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if s.HasPendingQuestion() || s.hasPendingToolCall("canceled") {
		t.Fatal("canceled question came back as pending")
	}
	for len(events) > 0 {
		call := (<-events).Data.(types.ToolCall)
		if call.IsAnsweredAsk() {
			t.Fatal("cancellation cannot produce an answer")
		}
		if len(events) == 0 && call.Status != "failed" {
			t.Fatalf("last state after cancel: %q", call.Status)
		}
	}
}
