package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func runServer(t *testing.T, s *Server, input string) []map[string]any {
	t.Helper()
	var out strings.Builder
	if err := s.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var replies []map[string]any
	sc := bufio.NewScanner(strings.NewReader(out.String()))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("reply is not JSON: %q: %v", line, err)
		}
		replies = append(replies, msg)
	}
	return replies
}

func testServer(calls *[]string) *Server {
	return &Server{
		Name:    "mindfs-test",
		Version: "test",
		Tools: []Tool{
			{
				Name:        "echo",
				Description: "echo back",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
				Call: func(_ context.Context, args map[string]any) (any, error) {
					*calls = append(*calls, str(args["text"]))
					return map[string]any{"echo": str(args["text"])}, nil
				},
			},
			{
				Name: "boom",
				Call: func(context.Context, map[string]any) (any, error) {
					return nil, errors.New("kaboom")
				},
			},
		},
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func TestServeInitializeAdvertisesTools(t *testing.T) {
	var calls []string
	replies := runServer(t, testServer(&calls), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`+"\n")
	if len(replies) != 1 {
		t.Fatalf("replies = %d, want 1", len(replies))
	}
	res, _ := replies[0]["result"].(map[string]any)
	if res["protocolVersion"] != "2024-11-05" {
		t.Fatalf("protocolVersion = %v", res["protocolVersion"])
	}
	caps, _ := res["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Fatalf("capabilities.tools missing: %v", caps)
	}
	info, _ := res["serverInfo"].(map[string]any)
	if info["name"] != "mindfs-test" {
		t.Fatalf("serverInfo = %v", info)
	}
}

func TestServeToolsListAndCall(t *testing.T) {
	var calls []string
	input := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}` + "\n"
	replies := runServer(t, testServer(&calls), input)
	if len(replies) != 2 {
		t.Fatalf("replies = %d, want 2", len(replies))
	}
	list, _ := replies[0]["result"].(map[string]any)
	tools, _ := list["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %v", list["tools"])
	}
	first, _ := tools[0].(map[string]any)
	if first["name"] != "echo" || first["inputSchema"] == nil {
		t.Fatalf("tool[0] = %v", first)
	}

	call, _ := replies[1]["result"].(map[string]any)
	if call["isError"] == true {
		t.Fatalf("echo reported error: %v", call)
	}
	content, _ := call["content"].([]any)
	block, _ := content[0].(map[string]any)
	if block["type"] != "text" || !strings.Contains(block["text"].(string), `"echo":"hi"`) {
		t.Fatalf("content = %v", content)
	}
	if len(calls) != 1 || calls[0] != "hi" {
		t.Fatalf("calls = %v", calls)
	}
}

func TestServeToolErrorBecomesIsErrorResult(t *testing.T) {
	var calls []string
	replies := runServer(t, testServer(&calls), `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"boom"}}`+"\n")
	res, _ := replies[0]["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("result = %v, want isError", res)
	}
	content, _ := res["content"].([]any)
	block, _ := content[0].(map[string]any)
	if block["text"] != "kaboom" {
		t.Fatalf("text = %v", block["text"])
	}
}

func TestServeUnknownToolAndMethod(t *testing.T) {
	var calls []string
	input := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}` + "\n" +
		`{"jsonrpc":"2.0","id":6,"method":"resources/list"}` + "\n"
	replies := runServer(t, testServer(&calls), input)
	for i, want := range []float64{-32602, -32601} {
		errObj, _ := replies[i]["error"].(map[string]any)
		if errObj == nil || errObj["code"] != want {
			t.Fatalf("reply %d = %v, want error code %v", i, replies[i], want)
		}
	}
}

func TestServeNotificationsAreSilent(t *testing.T) {
	var calls []string
	replies := runServer(t, testServer(&calls), `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	if len(replies) != 0 {
		t.Fatalf("notification produced replies: %v", replies)
	}
}

func TestServeMalformedLineReturnsParseError(t *testing.T) {
	var calls []string
	replies := runServer(t, testServer(&calls), "{not json\n")
	if len(replies) != 1 {
		t.Fatalf("replies = %v", replies)
	}
	errObj, _ := replies[0]["error"].(map[string]any)
	if errObj == nil || errObj["code"] != float64(-32700) {
		t.Fatalf("error = %v", replies[0])
	}
}