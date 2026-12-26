package codex

import (
	"context"
	"errors"
	"strings"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

// subagentObserver 共享父 app-server，但所有监听状态和回调属于子线程。
// 订阅不传父会话配置，避免 thread/resume 时覆盖子线程的模型和推理强度。
type subagentObserver struct {
	*session
	model  string
	effort string
}

func (s *session) SubagentObserver(threadID, model, effort string) types.Session {
	threadID = strings.TrimSpace(threadID)
	if s == nil || s.client == nil || threadID == "" {
		return nil
	}
	child := &session{
		client:        s.client,
		thread:        s.client.ResumeThread(threadID, sdk.ThreadOptions{}),
		threadID:      threadID,
		questionWaits: make(map[string]chan codexAskUserAnswerResult),
	}
	return &subagentObserver{session: child, model: strings.TrimSpace(model), effort: strings.TrimSpace(effort)}
}

func (o *subagentObserver) CurrentModel() string { return o.model }

var errObserverReadOnly = errors.New("subagent observer is read-only")

func (o *subagentObserver) SendMessage(context.Context, string) error { return errObserverReadOnly }
func (o *subagentObserver) AnswerQuestion(context.Context, types.AskUserAnswer) error {
	return errObserverReadOnly
}
func (o *subagentObserver) SetModel(context.Context, string) error  { return errObserverReadOnly }
func (o *subagentObserver) SetMode(context.Context, string) error   { return errObserverReadOnly }
func (o *subagentObserver) SetPlanMode(context.Context, bool) error { return errObserverReadOnly }
func (o *subagentObserver) Close() error                            { return o.CancelCurrentTurn() }

func (o *subagentObserver) SubscribeThreadEvents(ctx context.Context) error {
	turnCtx, turnID := o.turn.Begin(ctx)
	defer o.turn.End(turnID)
	since := time.Now()
	// SDK 把订阅 ctx 取消解释为 turn/interrupt。观察方的取消只断开事件消费，
	// 底层继续读到子轮自然结束，避免取消监听时打断正在工作的子代理。
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(turnCtx))
	stream, err := o.client.SubscribeThreadEvents(streamCtx, o.threadID, sdk.ThreadOptions{})
	if err != nil {
		cancel()
		if unavailableSubagentResume(err) {
			return o.observeSavedTurn(turnCtx, o.threadID, since)
		}
		return err
	}
	_, err = o.handleTurnEvents(turnCtx, stream.Events)
	if turnCtx.Err() != nil {
		go func() {
			for range stream.Events {
			}
			cancel()
		}()
		return turnCtx.Err()
	}
	cancel()
	if unavailableSubagentResume(err) {
		return o.observeSavedTurn(turnCtx, o.threadID, since)
	}
	return err
}

func unavailableSubagentResume(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "cannot resume an unloaded multi-agent v2 sub-agent") ||
		strings.Contains(message, "thread/resume") && (strings.Contains(message, "not supported") || strings.Contains(message, "method not found"))
}
