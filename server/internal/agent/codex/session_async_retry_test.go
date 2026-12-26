package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

type asyncRetryExec struct {
	mu    sync.Mutex
	calls []sdk.CodexExecArgs
}

func (e *asyncRetryExec) Run(args sdk.CodexExecArgs) <-chan sdk.ExecResult {
	e.mu.Lock()
	e.calls = append(e.calls, args)
	index := len(e.calls)
	e.mu.Unlock()
	results := make(chan sdk.ExecResult, 3)
	switch index {
	case 1:
		results <- sdk.ExecResult{Line: asyncQuestionLine}
		results <- sdk.ExecResult{Line: codexTurnCompletedLine}
	case 2:
		results <- sdk.ExecResult{Line: `{"type":"thread.started","thread_id":"th"}`}
		results <- sdk.ExecResult{Line: `{"type":"error","message":"resume failed"}`}
	case 3:
		results <- sdk.ExecResult{Line: `{"type":"turn.started"}`}
		results <- sdk.ExecResult{Line: codexTurnCompletedLine}
	default:
		results <- sdk.ExecResult{Error: errors.New("unexpected attempt")}
	}
	close(results)
	return preserveQuestions(args.Context, results)
}

func (e *asyncRetryExec) RPCCall(context.Context, string, any) (json.RawMessage, error) {
	return nil, errors.New("steer must not be called after completed turn")
}

func TestAsyncAskResumeFailureKeepsQuestionRetryable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exec := &asyncRetryExec{}
	client := sdk.NewCodexWithExec(exec, sdk.CodexOptions{})
	s := &session{client: client, thread: client.ResumeThread("th", sdk.ThreadOptions{}), threadID: "th"}
	asks := make(chan types.ToolCall, 1)
	s.OnUpdate(func(event types.Event) {
		if call, ok := event.Data.(types.ToolCall); ok && call.Kind == types.ToolKindAskUser {
			asks <- call
		}
	})
	done := make(chan error, 1)
	go func() { done <- s.SendMessage(ctx, "start") }()
	var call types.ToolCall
	select {
	case call = <-asks:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	s.questionMu.Lock()
	ask := s.asyncAsk
	s.questionMu.Unlock()
	if ask == nil {
		t.Fatal("question not registered")
	}
	select {
	case <-ask.finished:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	answer := types.AskUserAnswer{ToolUseID: call.CallID, Answers: map[string]string{"q_0": "B", "q_1": "明天"}}
	if err := s.AnswerQuestion(ctx, answer); err == nil || !strings.Contains(err.Error(), "resume failed") {
		t.Fatalf("first answer must report resume failure, got %v", err)
	}
	if !s.HasPendingQuestion() || len(asks) != 0 {
		t.Fatal("failed resume must keep the same question answerable")
	}
	if err := s.AnswerQuestion(ctx, answer); err != nil {
		t.Fatalf("retry answer: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("turn failed after successful retry: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if s.HasPendingQuestion() || len(asks) != 1 || (<-asks).Status != "complete" {
		t.Fatal("successful retry must close the question")
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	if len(exec.calls) != 3 {
		t.Fatalf("got %d total calls, want 3", len(exec.calls))
	}
	for _, attempt := range exec.calls[1:] {
		if attempt.ThreadId == nil || *attempt.ThreadId != "th" || !strings.Contains(attempt.Input, "B") || !strings.Contains(attempt.Input, "明天") {
			t.Fatalf("retry lost original thread or answer: %#v", attempt)
		}
	}
}
