package claude

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/roasbeef/claude-agent-sdk-go"
	"mindfs/server/internal/agent/types"
)

// Exercise the actual CLI JSON boundary. Constructing sdk.UserMessage directly
// would miss fields discarded by the SDK before the dispatch loop.
func dispatchToolWire(t *testing.T, s *session, lines ...string) {
	t.Helper()
	runner := sdk.NewMockSubprocessRunner()
	opts := sdk.DefaultOptions()
	transport := newToolWireTransport(runner, &opts)
	if err := transport.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	for _, line := range lines {
		if _, err := fmt.Fprintln(runner.StdoutPipe, line); err != nil {
			t.Fatal(err)
		}
	}
	runner.StdoutPipe.Close()
	for msg, err := range transport.ReadMessages(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		s.dispatchMessage(msg)
	}
}

func TestClaudeToolWireParallelResults(t *testing.T) {
	var calls []types.ToolCall
	s := &session{onUpdate: func(e types.Event) {
		if tc, ok := e.Data.(types.ToolCall); ok {
			calls = append(calls, tc)
		}
	}}
	dispatchToolWire(t, s,
		`{"type":"assistant","uuid":"one","message":{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"Bash","input":{"command":"first"}},{"type":"tool_use","id":"b","name":"Read","input":{"file_path":"file.txt"}}]}}`,
		`{"type":"user","parent_tool_use_id":null,"message":{"content":[{"type":"tool_result","tool_use_id":"b","content":"missing","is_error":true}]},"tool_use_result":"missing"}`,
		`{"type":"tool_progress","tool_use_id":"b","tool_name":"Read"}`,
		`{"type":"tool_progress","tool_use_id":"a-heartbeat-0","tool_name":"Bash"}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"b","content":"duplicate"}]},"tool_use_result":"duplicate"}`,
	)
	if len(calls) != 3 || calls[2].CallID != "b" || calls[2].Status != "failed" || s.hasPendingToolCall("b") || !s.hasPendingToolCall("a") {
		t.Fatalf("parallel result and delayed progress: %#v", calls)
	}
	dispatchToolWire(t, s,
		`{"type":"tool_progress","tool_use_id":"a","tool_name":"Bash"}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"short"}]},"tool_use_result":{"stdout":"full output"}}`,
		`{"type":"tool_progress","tool_use_id":"a","tool_name":"Bash"}`,
	)
	if len(calls) != 5 || calls[3].Status != "running" || calls[4].CallID != "a" || calls[4].Status != "complete" || calls[4].Meta["output"] != "full output" || s.hasAnyPendingToolCall() {
		t.Fatalf("final result: %#v", calls)
	}
}

func TestClaudeToolWireNestedBatch(t *testing.T) {
	var updates []types.ToolCall
	s := &session{onUpdate: func(e types.Event) {
		if tc, ok := e.Data.(types.ToolCall); ok {
			updates = append(updates, tc)
		}
	}}
	for _, id := range []string{"parent", "child-a", "child-b", "idle"} {
		s.trackPendingToolCall(types.ToolCall{CallID: id, Kind: types.ToolKindExecute, Status: "running"})
	}
	dispatchToolWire(t, s,
		`{"type":"user","parent_tool_use_id":"parent","message":{"content":[{"type":"tool_result","tool_use_id":"child-b","content":[{"type":"text","text":"second"}]},{"type":"tool_result","tool_use_id":"child-a","content":"first","is_error":true}]},"tool_use_result":{"stdout":"not a per-call result"}}`,
		`{"type":"user","parent_tool_use_id":"parent","message":{"content":[{"type":"tool_result","tool_use_id":"idle","content":""}]}}`,
	)
	if len(updates) != 3 || !s.hasPendingToolCall("parent") || s.hasPendingToolCall("idle") {
		t.Fatalf("batch consumed the wrong calls: %#v", updates)
	}
	for i, want := range []string{"child-b:complete:second", "child-a:failed:first", "idle:complete:"} {
		u := updates[i]
		out, _ := u.Meta["output"].(string)
		if got := strings.Join([]string{u.CallID, u.Status, out}, ":"); got != want {
			t.Errorf("update %d = %q, want %q", i, got, want)
		}
	}
}

// A real SDK client must use the same result-aware reader as the unit tests.
// The stub waits after returning b so a can be checked while it is still live.
func TestClaudeToolWireOpenSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub CLI uses /bin/sh")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "claude")
	script := `#!/bin/sh
IFS= read -r init
id=$(printf '%s' "$init" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$id"
IFS= read -r prompt
echo '{"type":"assistant","uuid":"calls","message":{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"Bash","input":{"command":"first"}},{"type":"tool_use","id":"b","name":"Bash","input":{"command":"second"}}]}}'
echo '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":"done"}]},"tool_use_result":{"stdout":"done"}}'
IFS= read -r stop
`
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	live, err := NewRuntime().OpenSession(ctx, OpenOptions{AgentName: "claude", SessionKey: "light-test", Command: stub, RootPath: dir, Model: "sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	s := live.(*session)
	defer s.Close()
	if s.ProcessID() <= 0 {
		t.Fatal("lost CLI process identity")
	}
	results := make(chan types.ToolCall, 4)
	s.OnUpdate(func(e types.Event) {
		if e.Type == types.EventTypeToolUpdate {
			results <- e.Data.(types.ToolCall)
		}
	})
	if err := s.stream.Send(ctx, "stub request"); err != nil {
		t.Fatal(err)
	}
	select {
	case tc := <-results:
		if tc.CallID != "b" || tc.Status != "complete" || !s.hasPendingToolCall("a") || s.hasPendingToolCall("b") {
			t.Fatalf("wrong result: %#v", tc)
		}
	case <-ctx.Done():
		t.Fatal("no tool completion during active turn")
	}
}

func TestClaudeToolWireResultIDFallback(t *testing.T) {
	var calls []types.ToolCall
	s := &session{onUpdate: func(e types.Event) { calls = append(calls, e.Data.(types.ToolCall)) }}
	for _, id := range []string{"child", "parent"} {
		s.trackPendingToolCall(types.ToolCall{CallID: id, Kind: types.ToolKindExecute, Status: "running"})
	}
	dispatchToolWire(t, s,
		`{"type":"user","parent_tool_use_id":"parent","message":{"content":[{"type":"tool_result","is_error":true,"content":"failed"}]},"tool_use_result":{"tool_use_id":"child","stderr":"failed"}}`,
		`{"type":"user","parent_tool_use_id":"parent","message":{"content":[{"type":"tool_result","content":"late without id"}]},"tool_use_result":{}}`,
	)
	if len(calls) != 1 || calls[0].CallID != "child" || calls[0].Status != "failed" || !s.hasPendingToolCall("parent") {
		t.Fatalf("result fell through to the parent or disappeared: %#v", calls)
	}
}
