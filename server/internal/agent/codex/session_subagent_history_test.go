package codex

import (
	"context"
	"encoding/json"
	"errors"
	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
	"testing"
	"time"
)

type childHistoryExec struct{ sdk.Exec }

func (childHistoryExec) RPCCall(_ context.Context, method string, params any) (json.RawMessage, error) {
	p := params.(map[string]any)
	if method != "thread/turns/list" || p["threadId"] != "child" || p["itemsView"] != "full" || p["limit"] != 1 {
		return nil, errors.New("unexpected history request")
	}
	return json.RawMessage(`{"data":[{"id":"latest","startedAt":100,"status":"completed","items":[
 {"id":"u","type":"userMessage","content":[]},
 {"id":"parent","type":"subAgentActivity","agentPath":"/root","agentThreadId":"parent","kind":"interacted"},
 {"type":"commandExecution","id":"c","status":"completed","command":"echo result","aggregatedOutput":"result"},
 {"type":"agentMessage","id":"m","text":"done"}
 ]}]}`), nil
}
func TestSubagentReadbackUsesChildItemsOnly(t *testing.T) {
	s := &session{client: sdk.NewCodexWithExec(childHistoryExec{}, sdk.CodexOptions{}), threadID: "child"}
	var events []types.Event
	s.OnUpdate(func(ev types.Event) { events = append(events, ev) })
	if err := s.observeSavedTurn(context.Background(), "child", time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].SessionID != "child" || events[0].Data.(types.ToolCall).Content[0].Text != "result" || events[1].Data.(types.MessageChunk).Content != "done" {
		t.Fatalf("bad child replay: %+v", events)
	}
	if err := s.observeSavedTurn(context.Background(), "other", time.Now()); err == nil {
		t.Fatal("accepted another thread")
	}
}
