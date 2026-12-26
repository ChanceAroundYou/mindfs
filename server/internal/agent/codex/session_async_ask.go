package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

// SDK 的 AgentMessageItem 只保留 text。在 SDK 解码前把带 questions 的完成事件
// 标记为 RawEvent，保留原线程、轮次和问题。普通消息仍由 SDK 处理。
type questionExec struct{ *sdk.AppServerExec }

func (e questionExec) Run(args sdk.CodexExecArgs) <-chan sdk.ExecResult {
	return preserveQuestions(args.Context, e.AppServerExec.Run(args))
}

func (e questionExec) SubscribeThreadEvents(args sdk.CodexExecArgs) <-chan sdk.ExecResult {
	return preserveQuestions(args.Context, e.AppServerExec.SubscribeThreadEvents(args))
}

const asyncAskEvent = "mindfs.codex.ask"

func preserveQuestions(ctx context.Context, source <-chan sdk.ExecResult) <-chan sdk.ExecResult {
	out := make(chan sdk.ExecResult)
	go func() {
		defer close(out)
		for result := range source {
			if strings.Contains(result.Line, `"questions"`) {
				if request, ok := asyncQuestion(result.Line); ok {
					data, _ := json.Marshal(struct {
						Type string `json:"type"`
						sdk.AskUserRequest
					}{asyncAskEvent, request})
					result.Line = string(data)
				}
			}
			select {
			case out <- result:
			case <-ctx.Done():
				for range source {
				}
				return
			}
		}
	}()
	return out
}

func asyncQuestion(line string) (sdk.AskUserRequest, bool) {
	var event struct {
		Type, ThreadID, TurnID string
		Item                   struct {
			Type, ID  string
			Questions []struct {
				Title   string
				Options []string
			}
		}
	}
	var req sdk.AskUserRequest
	if json.Unmarshal([]byte(line), &event) != nil || event.Type != "item.completed" || event.Item.Type != "agentMessage" || event.Item.ID == "" || event.ThreadID == "" || event.TurnID == "" {
		return req, false
	}
	req.ItemID, req.ThreadID, req.TurnID = event.Item.ID, event.ThreadID, event.TurnID
	for i, q := range event.Item.Questions {
		title := strings.TrimSpace(q.Title)
		if title == "" {
			return req, false
		}
		question := sdk.AskUserQuestion{ID: fmt.Sprintf("q_%d", i), Question: title}
		for _, option := range q.Options {
			if label := strings.TrimSpace(option); label != "" {
				question.Options = append(question.Options, sdk.AskUserQuestionOption{Label: label})
			}
		}
		req.Questions = append(req.Questions, question)
	}
	return req, len(req.Questions) > 0
}

type asyncAsk struct {
	sending  bool
	request  sdk.AskUserRequest
	answer   chan asyncReply
	done     chan struct{}
	finished chan struct{}
}

func (s *session) openAsyncAsk(req sdk.AskUserRequest) *asyncAsk {
	ask := &asyncAsk{request: req, answer: make(chan asyncReply), finished: make(chan struct{}), done: make(chan struct{})}
	s.questionMu.Lock()
	s.asyncAsk = ask
	s.questionMu.Unlock()
	s.emit(types.Event{Type: types.EventTypeToolCall, SessionID: req.ThreadID, Data: ask.toolCall()})
	return ask
}

func (ask *asyncAsk) toolCall() types.ToolCall {
	call := codexAskUserToolCall(ask.request.ItemID, ask.request)
	call.RawType = "request_user_input_async"
	call.Meta["rawType"] = call.RawType
	return call
}

func (s *session) closeAsyncAsk(ask *asyncAsk) {
	s.questionMu.Lock()
	defer s.questionMu.Unlock()
	if ask == nil {
		return
	}
	close(ask.done)
	if s.asyncAsk == ask {
		s.asyncAsk = nil
	}
}

// 活动轮次只接受带 expectedTurnId 的回答。若 Codex 已结束本轮，原线程
// 等待答案后用下一轮接续，MindFS 对外只发送一次完成事件。
func (s *session) answerAsync(ctx context.Context, ask *asyncAsk, answers map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var text strings.Builder
	text.WriteString("用户回答：\n")
	for _, q := range ask.request.Questions {
		a := strings.TrimSpace(answers[q.ID])
		if a == "" {
			return errors.New("missing answer for " + q.ID)
		}
		fmt.Fprintf(&text, "%s\n%s\n", q.Question, a)
	}
	s.questionMu.Lock()
	if s.asyncAsk != ask || ask.sending {
		s.questionMu.Unlock()
		return errors.New("question is not pending")
	}
	ask.sending = true
	s.questionMu.Unlock()
	defer func() {
		s.questionMu.Lock()
		ask.sending = false
		s.questionMu.Unlock()
	}()
	delivery := asyncReply{text: text.String(), answers: maps.Clone(answers), ctx: ctx, ack: make(chan error, 1)}
	for {
		select {
		case ask.answer <- delivery:
		case <-ask.done:
			return errors.New("question closed before delivery")
		case <-ctx.Done():
			return ctx.Err()
		}
		// 无缓冲交接后，事件循环必定确认结果。断连不能撤回已经受理的答案。
		err := <-delivery.ack
		if !errors.Is(err, errAskTurnEnded) {
			return err
		}
		// app-server 已结束本轮，turn.completed 还在路上。等同一张卡进入接续阶段。
		select {
		case <-ask.finished:
		case <-ask.done:
			return errors.New("question closed before delivery")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type asyncReply struct {
	text    string
	answers map[string]string
	ctx     context.Context
	ack     chan error
}

var errAskTurnEnded = errors.New("codex ask turn already ended")

// 由消费轮次事件的同一协程提交和更新卡片，避免下一问或 turn.completed 抢先收口。
func (s *session) steerAnswer(ctx context.Context, ask *asyncAsk, reply asyncReply) error {
	rpcCtx, cancel := context.WithTimeout(reply.ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	_, err := s.client.AppServerRPC(rpcCtx, "turn/steer", map[string]any{
		"threadId": ask.request.ThreadID, "expectedTurnId": ask.request.TurnID,
		"input": []map[string]string{{"type": "text", "text": reply.text}},
	})
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no active turn") {
		return errAskTurnEnded
	}
	return err
}

func (s *session) finishAsyncAnswer(ask *asyncAsk, reply asyncReply) {
	s.closeAsyncAsk(ask)
	s.emitAnsweredAsk(ask.toolCall(), reply.answers)
	reply.ack <- nil
}

// RunStreamed 建立的是本地通道。收到首条有效轮次事件才说明 app-server
// 已受理答案，启动出错时保留提问，让上层撤回已回答标记并允许重试。
func (s *session) resumeAfterAsk(ctx context.Context, ask *asyncAsk) (sdk.ThreadEvent, <-chan sdk.ThreadEvent, error) {
	close(ask.finished)
	for {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case reply := <-ask.answer:
			first, events, err := s.startAnswerTurn(ctx, ask.request.ThreadID, reply.text)
			if err != nil {
				reply.ack <- err
				continue
			}
			s.finishAsyncAnswer(ask, reply)
			return first, events, nil
		}
	}
}

func (s *session) startAnswerTurn(ctx context.Context, threadID, text string) (sdk.ThreadEvent, <-chan sdk.ThreadEvent, error) {
	s.mu.RLock()
	thread := s.thread
	current := s.threadID
	s.mu.RUnlock()
	if thread == nil || threadID != current {
		return nil, nil, errors.New("codex question thread changed")
	}
	stream, err := thread.RunStreamed(text, sdk.TurnOptions{Context: ctx})
	if err != nil {
		return nil, nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case first, ok := <-stream.Events:
			if !ok {
				return nil, nil, errors.New("codex answer stream ended before turn started")
			}
			switch event := first.(type) {
			case *sdk.ThreadStartedEvent:
				// SDK 可在 turn/start 被受理前发送 thread.started。
				continue
			case *sdk.ThreadErrorEvent:
				return nil, nil, errors.New(event.Message)
			case *sdk.TurnFailedEvent:
				return nil, nil, errors.New(event.Error.Message)
			}
			return first, stream.Events, nil
		}
	}
}
