package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	ask := &asyncAsk{request: req, answer: make(chan asyncReply, 1), finished: make(chan struct{}), done: make(chan struct{})}
	s.questionMu.Lock()
	s.asyncAsk = ask
	s.questionMu.Unlock()
	call := codexAskUserToolCall(req.ItemID, req)
	call.RawType = "request_user_input_async"
	call.Meta["rawType"] = call.RawType
	s.emit(types.Event{Type: types.EventTypeToolCall, SessionID: req.ThreadID, Data: call})
	return ask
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
	reply := text.String()
	select {
	case <-ask.finished:
	default:
		rpcCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := s.client.AppServerRPC(rpcCtx, "turn/steer", map[string]any{
			"threadId": ask.request.ThreadID, "expectedTurnId": ask.request.TurnID,
			"input": []map[string]string{{"type": "text", "text": reply}},
		})
		if err == nil {
			reply = ""
		} else if !strings.Contains(strings.ToLower(err.Error()), "no active turn") {
			return err
		}
	}
	s.questionMu.Lock()
	if s.asyncAsk != ask {
		s.questionMu.Unlock()
		return errors.New("question is not pending")
	}
	if reply == "" {
		// turn/steer 已确认接收，后续 turn.completed 正常收尾。
		s.asyncAsk = nil
		ask.answer <- asyncReply{}
		s.questionMu.Unlock()
		return nil
	}
	s.questionMu.Unlock()
	delivery := asyncReply{text: reply, ack: make(chan error, 1)}
	select {
	case <-ask.done:
		return errors.New("question closed before delivery")
	case <-ctx.Done():
		return ctx.Err()
	case <-ask.finished:
	}
	select {
	case ask.answer <- delivery:
	case <-ask.done:
		return errors.New("question closed before delivery")
	case <-ctx.Done():
		return ctx.Err()
	}
	// 入队后以实际投递结果为准，避免请求断开时回滚已提交的答案。
	select {
	case err := <-delivery.ack:
		return err
	case <-ask.done:
		select {
		case err := <-delivery.ack:
			return err
		default:
			return errors.New("question closed before delivery")
		}
	}
}

type asyncReply struct {
	text string
	ack  chan error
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
			if reply.text == "" {
				return nil, nil, nil
			}
			first, events, err := s.startAnswerTurn(ctx, ask.request.ThreadID, reply.text)
			if err == nil {
				s.questionMu.Lock()
				if s.asyncAsk == ask {
					s.asyncAsk = nil
				}
				s.questionMu.Unlock()
			}
			reply.ack <- err
			if err == nil {
				return first, events, nil
			}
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
