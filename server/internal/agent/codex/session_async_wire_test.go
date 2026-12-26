package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

const codexAskWireHelperEnv = "MINDFS_CODEX_ASK_WIRE_HELPER"

// TestMain doubles as a tiny app-server executable when launched by the wire
// regression test. The environment marker keeps normal `go test` execution on
// the standard testing path; the SDK prepends its usual `app-server` argument.
func TestMain(m *testing.M) {
	if os.Getenv(codexAskWireHelperEnv) == "1" {
		os.Exit(serveCodexAskWireFixture())
	}
	os.Exit(m.Run())
}

func serveCodexAskWireFixture() int {
	reader := bufio.NewScanner(os.Stdin)
	reader.Buffer(make([]byte, 4096), 1024*1024)
	writer := bufio.NewWriter(os.Stdout)
	defer writer.Flush()
	for reader.Scan() {
		var request struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(reader.Bytes(), &request); err != nil {
			return 2
		}
		if request.ID == nil { // client notification
			continue
		}
		var result any = map[string]any{}
		switch request.Method {
		case "thread/start":
			result = map[string]any{"thread": map[string]any{"id": "th-wire"}}
		case "turn/start":
			result = map[string]any{"turn": map[string]any{"id": "turn-wire"}}
		case "turn/steer":
			var params struct {
				ThreadID       string `json:"threadId"`
				ExpectedTurnID string `json:"expectedTurnId"`
				Input          []struct {
					Text string `json:"text"`
				} `json:"input"`
			}
			if err := json.Unmarshal(request.Params, &params); err != nil || params.ThreadID != "th-wire" || params.ExpectedTurnID != "turn-wire" || len(params.Input) != 1 || !strings.Contains(params.Input[0].Text, "tomorrow") {
				return 3
			}
			result = map[string]any{"turnId": "turn-wire"}
		default:
			result = map[string]any{}
		}
		if err := writeCodexAskWireMessage(writer, map[string]any{"id": *request.ID, "result": result}); err != nil {
			return 4
		}
		if err := writer.Flush(); err != nil {
			return 5
		}
		switch request.Method {
		case "turn/start":
			// The SDK subscribes to local turn events immediately after the RPC
			// response. Give that goroutine a chance to install the subscription.
			time.Sleep(25 * time.Millisecond)
			if err := writeCodexAskWireMessage(writer, map[string]any{
				"method": "item/completed",
				"params": map[string]any{
					"threadId": "th-wire", "turnId": "turn-wire",
					"item": map[string]any{
						"id": "ask-wire", "type": "agentMessage", "text": "Which day?",
						"questions": []any{map[string]any{"title": "Which day?", "options": []string{"today", "tomorrow"}}},
					},
				},
			}); err != nil {
				return 6
			}
			if err := writer.Flush(); err != nil {
				return 7
			}
		case "turn/steer":
			if err := writeCodexAskWireMessage(writer, map[string]any{
				"method": "turn/completed",
				"params": map[string]any{"threadId": "th-wire", "turn": map[string]any{"id": "turn-wire", "status": "completed"}},
			}); err != nil {
				return 8
			}
			if err := writer.Flush(); err != nil {
				return 9
			}
		}
	}
	if err := reader.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 10
	}
	return 0
}

func writeCodexAskWireMessage(writer *bufio.Writer, message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := writer.Write(data); err != nil {
		return err
	}
	return writer.WriteByte('\n')
}

// Exercise the actual SDK app-server process, question event adapter, UI event
// shape, answer mapping, and turn/steer RPC as one wire-level regression path.
func TestAsyncAskAppServerWireRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := newClient(OpenOptions{Command: os.Args[0], Env: map[string]string{codexAskWireHelperEnv: "1"}})
	defer client.Close()
	s := &session{client: client, thread: client.StartThread(codexsdk.ThreadOptions{})}
	updates := make(chan types.Event, 4)
	s.OnUpdate(func(event types.Event) { updates <- event })

	done := make(chan error, 1)
	go func() { done <- s.SendMessage(ctx, "ask me") }()

	select {
	case event := <-updates:
		call, ok := event.Data.(types.ToolCall)
		if !ok || call.Kind != types.ToolKindAskUser || call.CallID != "ask-wire" || call.Status != "running" {
			t.Fatalf("unexpected ask event: %#v", event)
		}
		questions, ok := call.Meta["questions"].([]types.AskUserQuestionItem)
		if !ok || len(questions) != 1 || questions[0].Question != "Which day?" || questions[0].Options[1].Label != "tomorrow" {
			t.Fatalf("unexpected ask questions: %#v", call.Meta["questions"])
		}
		if err := s.AnswerQuestion(ctx, types.AskUserAnswer{ToolUseID: call.CallID, Answers: map[string]string{"q_0": "tomorrow"}}); err != nil {
			t.Fatalf("answer question: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if len(updates) != 2 {
		t.Fatalf("got %d extra updates after ask, want an answer update then completion", len(updates))
	}
	if event := <-updates; event.Type != types.EventTypeToolUpdate {
		t.Fatalf("expected an answer before completion: %#v", event)
	}
	if event := <-updates; event.Type != types.EventTypeMessageDone {
		t.Fatalf("unexpected final event: %#v", event)
	}
}
