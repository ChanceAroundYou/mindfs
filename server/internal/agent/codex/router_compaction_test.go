package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func TestRouterContextCompaction(t *testing.T) {
	const usage = `{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"v","tokenUsage":{"last":{"totalTokens":19999},"modelContextWindow":20000,"total":{"inputTokens":150000}}}}` + "\n"
	const start = `{"method":"item/started","params":{"threadId":"t","turnId":"v","item":{"type":"contextCompaction","id":"cmp"}}}` + "\n"
	const finish = `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"contextCompaction","id":"cmp","text":"private context"}}}` + "\n"
	const snapshot = `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"v","status":"completed","items":[{"type":"contextCompaction","id":"cmp"},{"type":"agentMessage","id":"m","phase":"final_answer","text":"real final"}]}}}` + "\n"
	const final = `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","text":"real final","phase":"final_answer"}}}` + "\n"
	for _, tc := range []struct {
		name, seq string
		reject    bool
	}{
		{"same-turn", usage + start + finish + final + doneRouter, false},
		{"snapshot", usage + start + finish + snapshot, false},
		{"incomplete", start + finish, true},
		{"stale", strings.Replace(start, `"v"`, `"old"`, 1) + finish + doneRouter, true},
		{"unexpected", strings.Replace(start, "contextCompaction", "commandExecution", 1) + doneRouter, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var answer string
			var notices, ends int
			s := routerSession{model: "astra", tools: routerWireTestSpecs(), update: func(e types.Event) {
				switch e.Type {
				case types.EventTypeCompact:
					if got := e.Data.(types.CompactNotice); got.ID != "cmp" || got.Summary != "" || got.Status != "complete" {
						t.Fatalf("notice %+v", got)
					}
					notices++
				case types.EventTypeMessageChunk:
					answer += e.Data.(types.MessageChunk).Content
				case types.EventTypeMessageDone:
					done := e.Data.(types.MessageDone)
					if done.ContextWindow.TotalTokens != 0 || done.TokenUsage == nil || done.TokenUsage.InputTokens != 150000 {
						t.Fatalf("stale window or lost usage %+v", done)
					}
					ends++
				}
			}}
			err := s.exchange(t.Context(), strings.NewReader(readyRouter+tc.seq), &bytes.Buffer{}, "brief")
			if tc.reject {
				if err == nil || answer != "" || ends != 0 {
					t.Fatalf("invalid turn %v", err)
				}
				return
			}
			if err != nil || notices != 1 || ends != 1 || answer != "real final" {
				t.Fatalf("notices=%d ends=%d answer=%q err=%v", notices, ends, answer, err)
			}
		})
	}
}

// Run the actual CLI, simulating a full context after one tool step. No
// credentials or upstream network are used. The summary must stay internal.
func TestRouterCLICompaction(t *testing.T) {
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("requires Codex CLI")
	}
	var requests, calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n := requests.Add(1)
		t.Logf("request=%d size=%d", n, len(b))
		w.Header().Set("Content-Type", "text/event-stream")
		used := 120
		item := `{"type":"message","role":"assistant","status":"completed","id":"msg_final","phase":"final_answer","content":[{"type":"output_text","text":"normal answer"}]}`
		switch n {
		case 1:
			item = `{"type":"function_call","name":"router_test","id":"fc_1","call_id":"call_one","arguments":"{}"}`
			used = 2000000
		case 2:
			item = `{"type":"message","role":"assistant","status":"completed","id":"msg_summary","content":[{"type":"output_text","text":"hidden summary"}]}`
		case 3:
			if !bytes.Contains(b, []byte("hidden summary")) {
				t.Error("missing compacted context")
			}
		default:
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r"}}`, `{"type":"response.output_item.done","item":`+item+`}`, fmt.Sprintf(`{"type":"response.completed","response":{"id":"r","status":"completed","output":[%s],"usage":{"input_tokens":%d,"output_tokens":10,"total_tokens":%d}}}`, item, used, used+10))
	}))
	defer provider.Close()
	var answer string
	var notices int
	s := routerSession{model: "gpt-6.3-astra", command: cli, endpoint: provider.URL + "/responses", key: "fixture", instructions: "Answer the user.", tools: routerWireTestSpecs(), update: func(e types.Event) {
		switch e.Type {
		case types.EventTypeMessageChunk:
			answer += e.Data.(types.MessageChunk).Content
		case types.EventTypeCompact:
			notices++
		}
	}}
	s.tools[0].Handler = func(context.Context, json.RawMessage) (string, error) { calls.Add(1); return "observed", nil }
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	err = s.SendMessage(ctx, "read then report")
	if err != nil || answer != "normal answer" || notices != 1 || calls.Load() != 1 || requests.Load() != 3 {
		t.Fatalf("err=%v answer=%q compactions=%d calls=%d requests=%d", err, answer, notices, calls.Load(), requests.Load())
	}
}
