package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"mindfs/server/internal/agent/types"
)

const readyRouter = `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"t","ephemeral":true,"environments":[]},"model":"astra","sandbox":{"type":"readOnly","networkAccess":false},"approvalPolicy":"never"}}
{"id":3,"result":{"turn":{"id":"v"}}}
`
const callRouter = `{"method":"item/tool/call","id":0,"params":{"threadId":"t","turnId":"v","callId":"call","tool":"router_test","arguments":{}}}
`
const doneRouter = `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"v","status":"completed"}}}
`

func TestRouterExchangeRejectsStaleOrUnknownCalls(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(callRouter, `"v"`, `"old"`, 1), strings.Replace(callRouter, `"t"`, `"other"`, 1),
		strings.Replace(callRouter, "router_test", "shell", 1), strings.Replace(callRouter, "item/tool/call", "item/commandExecution/requestApproval", 1),
		strings.Replace(callRouter, `"tool":`, `"namespace":"other","tool":`, 1),
		strings.Replace(callRouter, `"arguments":{}`, `"arguments":null`, 1),
	} {
		s := routerSession{model: "astra", tools: routerWireTestSpecs()}
		s.tools[0].Handler = func(context.Context, json.RawMessage) (string, error) {
			t.Fatal("stale or unauthorized handler")
			return "", nil
		}
		if err := s.exchange(t.Context(), strings.NewReader(readyRouter+bad+doneRouter), &bytes.Buffer{}, "brief"); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
func TestRouterExchangeDeduplicatesAndReportsErrors(t *testing.T) {
	s := routerSession{model: "astra", tools: routerWireTestSpecs()}
	calls := 0
	s.tools[0].Handler = func(context.Context, json.RawMessage) (string, error) {
		calls++
		return "", errors.New("correct the field")
	}
	var out bytes.Buffer
	if err := s.exchange(t.Context(), strings.NewReader(readyRouter+callRouter+callRouter+doneRouter), &out, "brief"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || strings.Count(out.String(), "correct the field") != 2 || strings.Count(out.String(), `"success":false`) != 2 {
		t.Fatalf("calls %d: %s", calls, out.String())
	}
}
func TestRouterExchangeFailsClosed(t *testing.T) {
	s := routerSession{model: "astra", tools: routerWireTestSpecs()}
	for _, bad := range []string{readyRouter, strings.Replace(readyRouter, "astra", "fallback", 1) + doneRouter, strings.Replace(readyRouter, "readOnly", "dangerFullAccess", 1) + doneRouter, strings.Replace(readyRouter, "[]", "null", 1) + doneRouter, readyRouter + strings.Replace(doneRouter, "completed\"}}", "failed\"}}", 1)} {
		if err := s.exchange(t.Context(), strings.NewReader(bad), &bytes.Buffer{}, "brief"); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestRouterExchangeActivityWithoutDuplicateText(t *testing.T) {
	var activity []any
	var text string
	s := routerSession{model: "astra", tools: routerWireTestSpecs(), update: func(e types.Event) {
		switch e.Type {
		case types.EventTypeRouterActivity:
			activity = append(activity, e.Data)
		case types.EventTypeMessageChunk:
			text += e.Data.(types.MessageChunk).Content
		}
	}}
	const events = `{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"t","turnId":"v","delta":"partial"}}
{"method":"item/agentMessage/delta","params":{"threadId":"t","turnId":"v","delta":"OK"}}
{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","text":"OK"}}}
`
	if err := s.exchange(t.Context(), strings.NewReader(readyRouter+events+doneRouter), &bytes.Buffer{}, "brief"); err != nil {
		t.Fatal(err)
	}
	if len(activity) != 2 || activity[0] != types.RouterThinking || activity[1] != types.RouterGenerating || text != "OK" {
		t.Fatalf("activity=%v text=%q", activity, text)
	}
}

func TestRouterExchangeEarlyNotifications(t *testing.T) {
	before, ack, _ := strings.Cut(readyRouter, `{"id":3`)
	ack = `{"id":3` + ack
	const text = `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","text":"verified"}}}
`
	for _, tc := range []struct {
		name, frames string
		ok           bool
	}{
		{"message", before + text + ack + doneRouter, true},
		{"done", before + text + doneRouter + ack, true},
		{"missing_ack", before + text + doneRouter, false},
		{"wrong_thread", before + strings.Replace(text, `"t"`, `"other"`, 1) + ack + doneRouter, false},
		{"wrong_turn", before + strings.Replace(text, `"v"`, `"old"`, 1) + ack + doneRouter, false},
		{"early_callback", before + callRouter + ack + doneRouter, false},
		{"overflow", before + strings.Repeat(text, 129) + ack + doneRouter, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			s := routerSession{model: "astra", tools: routerWireTestSpecs(), update: func(e types.Event) {
				if e.Type == types.EventTypeMessageChunk {
					got += e.Data.(types.MessageChunk).Content
				}
			}}
			s.tools[0].Handler = func(context.Context, json.RawMessage) (string, error) {
				t.Fatal("called before binding")
				return "", nil
			}
			err := s.exchange(t.Context(), strings.NewReader(tc.frames), &bytes.Buffer{}, "brief")
			if (err == nil) != tc.ok || tc.ok && got != "verified" || !tc.ok && got != "" {
				t.Fatalf("text=%q err=%v", got, err)
			}
		})
	}
}

func TestRouterTurnOutputSchemaIsolation(t *testing.T) {
	const schema = `{"type":"object","properties":{},"required":[],"additionalProperties":false}`
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"review", types.WithRouterOutputSchema(t.Context(), json.RawMessage(schema)), schema},
		{"ordinary", t.Context(), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := routerSession{model: "astra", tools: routerWireTestSpecs()}
			var out bytes.Buffer
			if err := s.exchange(tc.ctx, strings.NewReader(readyRouter+doneRouter), &out, "brief"); err != nil {
				t.Fatal(err)
			}
			for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
				var frame struct {
					Method string
					Params struct{ OutputSchema json.RawMessage }
				}
				if err := json.Unmarshal(line, &frame); err != nil {
					t.Fatal(err)
				}
				if frame.Method == "turn/start" {
					if string(frame.Params.OutputSchema) != tc.want {
						t.Errorf("turn schema = %s", frame.Params.OutputSchema)
					}
					return
				}
				if frame.Params.OutputSchema != nil {
					t.Errorf("schema leaked to %s", frame.Method)
				}
			}
			t.Fatal("missing turn/start")
		})
	}
}

func TestRouterStructuredMessageBoundary(t *testing.T) {
	const msg = `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","text":"piece"}}}
`
	for _, structured := range []bool{false, true} {
		ctx := t.Context()
		if structured {
			ctx = types.WithRouterOutputSchema(ctx, json.RawMessage(`{"type":"object"}`))
		}
		var got []string
		s := routerSession{model: "astra", tools: routerWireTestSpecs(), update: func(e types.Event) {
			if chunk, ok := e.Data.(types.MessageChunk); ok {
				got = append(got, chunk.Content)
			}
		}}
		err := s.exchange(ctx, strings.NewReader(readyRouter+msg+msg+doneRouter), &bytes.Buffer{}, "brief")
		if structured {
			if err == nil || !strings.Contains(err.Error(), "multiple") || len(got) != 1 {
				t.Fatalf("structured: %v %v", got, err)
			}
		} else if err != nil || strings.Join(got, "|") != "piece|piece" {
			t.Fatalf("ordinary: %v %v", got, err)
		}
	}
}
