package codex

import (
	"context"
	"errors"
	"testing"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

func TestHasPendingQuestionTracksWaiters(t *testing.T) {
	s := &session{questionWaits: map[string]chan codexAskUserAnswerResult{}}
	if s.HasPendingQuestion() {
		t.Fatal("新会话不应有待回答提问")
	}
	s.questionWaits["call_1"] = make(chan codexAskUserAnswerResult, 1)
	if !s.HasPendingQuestion() {
		t.Fatal("waiter 登记后必须报告有待回答提问")
	}
	s.cancelPendingQuestions(errors.New("done"))
	if s.HasPendingQuestion() {
		t.Fatal("收口后不应再报告有待回答提问")
	}
}

func TestAskUserRequestPublishesCompletedCard(t *testing.T) {
	s := &session{threadID: "th"}
	events := make(chan types.Event, 2)
	s.OnUpdate(func(event types.Event) { events <- event })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	defer s.cancelPendingQuestions(errors.New("done"))
	done := make(chan error, 1)
	go func() {
		_, err := s.handleAskUserRequest(sdk.AskUserRequest{
			ItemID: "ask", ThreadID: "th", Questions: []sdk.AskUserQuestion{{ID: "when", Question: "什么时候？"}},
		})
		done <- err
	}()
	select {
	case <-events:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := s.AnswerQuestion(ctx, types.AskUserAnswer{ToolUseID: "ask", Answers: map[string]string{"q_0": "明天"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case update := <-events:
		call := update.Data.(types.ToolCall)
		if update.Type != types.EventTypeToolUpdate || call.CallID != "ask" || !call.IsAnsweredAsk() || call.Meta["answers"].(map[string]string)["q_0"] != "明天" {
			t.Fatalf("unexpected answer: %#v", update)
		}
	default:
		t.Fatal("accepted answer did not reach the running card")
	}
}
