package codex

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
)

// 已卸载的 v2 子代理不能再通过 thread/resume 观察。只读该子线程最近
// 一轮，排除上一轮和继承的上下文；回放与直播共用 SDK 的 item 解码。
type savedChildTurn struct {
	ID          string
	Status      string
	StartedAt   int64
	CompletedAt int64
	Items       []json.RawMessage
}

func (s *session) observeSavedTurn(ctx context.Context, threadID string, since time.Time) error {
	if threadID == "" || threadID != s.SessionID() {
		return errors.New("subagent thread changed")
	}
	var observed string
	deadline := time.Now().Add(12 * time.Second)
	for {
		var page struct{ Data []savedChildTurn }
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.client.AppServerRPCTyped(readCtx, "thread/turns/list", map[string]any{"threadId": threadID, "limit": 1, "itemsView": "full", "sortDirection": "desc"}, &page)
		cancel()
		if err != nil {
			return err
		}
		if len(page.Data) > 0 {
			turn := page.Data[0]
			if observed != "" && turn.ID != observed {
				return errors.New("subagent turn changed during readback")
			}
			if turn.ID != "" && (turn.StartedAt >= since.Unix()-1 || turn.CompletedAt >= since.Unix() || turn.Status == "inProgress") {
				observed = turn.ID
				if turn.Status != "inProgress" || time.Now().After(deadline) {
					return s.replaySavedChild(ctx, turn)
				}
			}
		}
		if time.Now().After(deadline) {
			return errors.New("no matching subagent turn")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (s *session) replaySavedChild(ctx context.Context, turn savedChildTurn) error {
	events := make(chan sdk.ThreadEvent, len(turn.Items))
	for _, item := range turn.Items {
		var event sdk.ItemCompletedEvent
		wrapped := append([]byte(`{"type":"item.completed","item":`), item...)
		if json.Unmarshal(append(wrapped, '}'), &event) != nil || event.Item == nil {
			continue
		}
		// 子线程中 subAgentActivity 的对端常是 /root，不能反向当成子代理。
		switch event.Item.GetType() {
		case "subAgentActivity", "userMessage":
			continue
		}
		events <- &event
	}
	close(events)
	_, err := s.handleTurnEvents(ctx, events)
	return err
}
