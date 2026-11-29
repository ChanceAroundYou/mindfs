package codex

import (
	"errors"
	"testing"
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
