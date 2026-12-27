package codex

import (
	"encoding/json"
	"mindfs/server/internal/agent/types"
	"testing"
)

func TestRouterWindowIsLastRequestNotAggregate(t *testing.T) {
	s := &routerSession{}
	var done types.MessageDone
	s.OnUpdate(func(e types.Event) { done = e.Data.(types.MessageDone) })
	r := routerRPC{s: s, thread: "a", turn: "b"}
	_, err := r.notification(routerFrame{Method: "thread/tokenUsage/updated", Params: json.RawMessage(`{"threadId":"a","turnId":"b","tokenUsage":{"total":{"inputTokens":311363,"totalTokens":312000},"last":{"totalTokens":21341},"modelContextWindow":258400}}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.notification(routerFrame{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"a","turn":{"id":"b","status":"completed"}}`)})
	if err != nil || done.ContextWindow.TotalTokens != 21341 || done.ContextWindow.ModelContextWindow != 258400 || done.TokenUsage.InputTokens != 311363 {
		t.Fatalf("wrong window %+v %v", done, err)
	}
}
