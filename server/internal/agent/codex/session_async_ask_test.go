package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

const asyncQuestionLine = `{"type":"item.completed","threadId":"th","turnId":"t1","item":{"type":"agentMessage","id":"msg1","text":"选择范围\n- A\n- B","questions":[{"title":"选择范围","options":["A","B"]},{"title":"补充说明","options":null}]}}`

type askTestExec struct {
	first   chan sdk.ExecResult
	resumed chan sdk.CodexExecArgs
	steered chan string
}

func (e *askTestExec) Run(args sdk.CodexExecArgs) <-chan sdk.ExecResult {
	if args.Input == "start" {
		return preserveQuestions(args.Context, e.first)
	}
	e.resumed <- args
	c := make(chan sdk.ExecResult, 1)
	c <- sdk.ExecResult{Line: codexTurnCompletedLine}
	close(c)
	return c
}
func (e *askTestExec) RPCCall(_ context.Context, method string, params any) (json.RawMessage, error) {
	b, _ := json.Marshal(params)
	e.steered <- method + string(b)
	return nil, nil
}

func TestAsyncAskCardRoundTrip(t *testing.T) {
	for _, mode := range []string{"active", "finished", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			e := &askTestExec{make(chan sdk.ExecResult, 4), make(chan sdk.CodexExecArgs, 1), make(chan string, 1)}
			client := sdk.NewCodexWithExec(e, sdk.CodexOptions{})
			s := &session{client: client, thread: client.ResumeThread("th", sdk.ThreadOptions{}), threadID: "th"}
			updates := make(chan types.Event, 8)
			s.OnUpdate(func(event types.Event) { updates <- event })
			e.first <- sdk.ExecResult{Line: asyncQuestionLine}
			e.first <- sdk.ExecResult{Line: asyncQuestionLine} // 重放同一通知
			if mode != "active" {
				e.first <- sdk.ExecResult{Line: codexTurnCompletedLine}
				close(e.first)
			}
			done := make(chan error, 1)
			go func() { done <- s.SendMessage(ctx, "start") }()
			select {
			case ev := <-updates:
				tc, ok := ev.Data.(types.ToolCall)
				if !ok || tc.Kind != types.ToolKindAskUser || tc.CallID != "msg1" || !s.HasPendingQuestion() {
					t.Fatalf("expected active ask, got %#v", ev)
				}
				qs := tc.Meta["questions"].([]types.AskUserQuestionItem)
				if len(qs) != 2 || qs[0].Options[1].Label != "B" || qs[1].Question != "补充说明" {
					t.Fatal(qs)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if mode == "cancel" {
				s.CancelCurrentTurn()
				if err := <-done; err == nil || s.HasPendingQuestion() {
					t.Fatal("cancel did not close ask")
				}
				return
			}
			if mode == "finished" {
				select {
				case <-done:
					t.Fatal("lost pending question")
				case <-s.asyncAsk.finished:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if err := s.AnswerQuestion(ctx, types.AskUserAnswer{ToolUseID: "msg1", Answers: map[string]string{"q_0": "B"}}); err == nil || !s.HasPendingQuestion() {
				t.Fatal("incomplete answer consumed ask")
			}
			if err := s.AnswerQuestion(ctx, types.AskUserAnswer{ToolUseID: "msg1", Answers: map[string]string{"q_0": "B", "q_1": "明天"}}); err != nil {
				t.Fatal(err)
			}
			select {
			case ev := <-updates:
				call, ok := ev.Data.(types.ToolCall)
				if !ok || ev.Type != types.EventTypeToolUpdate || call.CallID != "msg1" || call.Status != "complete" || call.RawType != "request_user_input_async" ||
					call.Meta["answers"].(map[string]string)["q_1"] != "明天" || len(call.Meta["questions"].([]types.AskUserQuestionItem)) != 2 {
					t.Fatalf("missing answer update before following output: %#v", ev)
				}
			default:
				t.Fatal("Codex accepted the answer but the running card was never updated")
			}
			select {
			case req := <-e.steered:
				if mode != "active" || !strings.Contains(req, "turn/steer") || !strings.Contains(req, `"expectedTurnId":"t1"`) || !strings.Contains(req, "明天") {
					t.Fatal(req)
				}
				e.first <- sdk.ExecResult{Line: codexTurnCompletedLine}
				close(e.first)
			case args := <-e.resumed:
				if mode != "finished" || *args.ThreadId != "th" || !strings.Contains(args.Input, "明天") {
					t.Fatal(args.Input)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := <-done; err != nil || s.HasPendingQuestion() {
				t.Fatal(err)
			}
			if len(updates) != 1 || (<-updates).Type != types.EventTypeMessageDone {
				t.Fatal("duplicate card or completion")
			}
		})
	}
}

func TestAsyncAskIgnoresOrdinaryMessages(t *testing.T) {
	for _, line := range []string{
		`{"type":"item.completed","item":{"type":"agentMessage","id":"a","text":"选择？\n- A\n- B","questions":null}}`,
		`{"type":"item.completed","threadId":"th","turnId":"t","item":{"type":"agentMessage","id":"a","text":"选择？","questions":[]}}`,
		strings.Replace(asyncQuestionLine, "agentMessage", "userMessage", 1),
		strings.Replace(asyncQuestionLine, "item.completed", "item.started", 1),
	} {
		if _, ok := asyncQuestion(line); ok {
			t.Fatalf("unexpected actionable card: %s", line)
		}
	}
}

// 模拟 app-server 先判定轮次结束，turn.completed 通知稍后才送达。
type endedAskExec struct{ *askTestExec }

func (e endedAskExec) RPCCall(context.Context, string, any) (json.RawMessage, error) {
	e.first <- sdk.ExecResult{Line: codexTurnCompletedLine}
	close(e.first)
	return nil, errors.New("no active turn")
}

func TestAsyncAskSteerRacesTurnEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	e := endedAskExec{&askTestExec{first: make(chan sdk.ExecResult, 1), resumed: make(chan sdk.CodexExecArgs, 1)}}
	client := sdk.NewCodexWithExec(e, sdk.CodexOptions{})
	s := &session{client: client, thread: client.ResumeThread("th", sdk.ThreadOptions{}), threadID: "th"}
	updates := make(chan types.Event, 4)
	s.OnUpdate(func(event types.Event) { updates <- event })
	e.first <- sdk.ExecResult{Line: asyncQuestionLine}
	done := make(chan error, 1)
	go func() { done <- s.SendMessage(ctx, "start") }()
	select {
	case <-updates:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := s.AnswerQuestion(ctx, types.AskUserAnswer{ToolUseID: "msg1", Answers: map[string]string{"q_0": "B", "q_1": "明天"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(e.resumed) != 1 || len(updates) != 2 || (<-updates).Type != types.EventTypeToolUpdate || (<-updates).Type != types.EventTypeMessageDone {
		t.Fatal("expected one accepted answer followed by completion")
	}
}
