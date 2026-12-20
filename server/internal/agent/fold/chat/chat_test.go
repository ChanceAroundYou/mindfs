package chat

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func fixtureBody(t *testing.T) []byte {
	t.Helper()
	body := `{
	  "model": "gemini-3.1-pro-preview",
	  "max_completion_tokens": 65535,
	  "stream": true,
	  "messages": [
	    {"role":"system","content":[{"text":"identity"}]},
	    {"role":"user","content":"read the file"},
	    {"role":"assistant","content":null,"tool_calls":[
	      {"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"Path\":\"/tmp/a.txt\"}"}},
	      {"id":"call_2","type":"function","function":{"name":"run_command","arguments":"{\"CommandLine\":\"ls\"}"}}
	    ]},
	    {"role":"tool","tool_call_id":"call_1","content":"{\"output\":\"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\"}"},
	    {"role":"tool","tool_call_id":"call_2","content":"{\"output\":\"ok\"}"},
	    {"role":"assistant","content":"done"}
	  ]
	}`
	if !json.Valid([]byte(body)) {
		t.Fatal("fixture is not valid JSON")
	}
	return []byte(body)
}

func TestScanPairsCallsAndToolResults(t *testing.T) {
	body := fixtureBody(t)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if conv.Model != "gemini-3.1-pro-preview" {
		t.Fatalf("model = %q", conv.Model)
	}
	if len(conv.Rounds) != 1 {
		t.Fatalf("rounds = %d, want 1", len(conv.Rounds))
	}
	round := conv.Rounds[0]
	if len(round.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(round.Results))
	}
	if round.Results[0].CallID != "call_1" || round.Results[0].ToolName != "read_file" {
		t.Fatalf("first result = %+v", round.Results[0])
	}
	if round.Results[1].CallID != "call_2" || round.Results[1].ToolName != "run_command" {
		t.Fatalf("second result = %+v", round.Results[1])
	}
	text, ok := New().Text(body, round.Results[0])
	if !ok || !strings.Contains(text, "AAAA") {
		t.Fatalf("text = %q, ok=%v", text, ok)
	}
	if round.Results[0].InputSummary == "" {
		t.Fatal("input summary is empty")
	}
}

func TestOpenRoundIsNeverFoldable(t *testing.T) {
	body := []byte(`{"model":"m","messages":[
	  {"role":"assistant","tool_calls":[
	    {"id":"a","type":"function","function":{"name":"read_file","arguments":"{}"}},
	    {"id":"b","type":"function","function":{"name":"run_command","arguments":"{}"}}
	  ]},
	  {"role":"tool","tool_call_id":"a","content":"{\"output\":\"one\"}"}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(conv.Rounds) != 1 || len(conv.Rounds[0].Results) != 0 {
		t.Fatalf("open round = %+v, want zero results", conv.Rounds)
	}
}

func TestArrayContentClosesRoundButIsNotText(t *testing.T) {
	body := []byte(`{"model":"m","messages":[
	  {"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"read_file","arguments":"{}"}}]},
	  {"role":"tool","tool_call_id":"a","content":[{"type":"text","text":"image"}]}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(conv.Rounds) != 1 || len(conv.Rounds[0].Results) != 1 {
		t.Fatalf("rounds = %+v", conv.Rounds)
	}
	result := conv.Rounds[0].Results[0]
	if !result.NonText || len(result.Parts) != 0 {
		t.Fatalf("result = %+v, want NonText with no parts", result)
	}
	if _, ok := New().Text(body, result); ok {
		t.Fatal("array content must not be foldable")
	}
}

func TestScanRejectsMissingMessages(t *testing.T) {
	for _, body := range []string{`{"model":"m"}`, `{"messages":{}}`, `[]`} {
		if _, err := New().Scan([]byte(body)); err == nil {
			t.Fatalf("%s: expected scan error", body)
		}
	}
}

func TestSpliceReplacesOnlyToolContent(t *testing.T) {
	body := fixtureBody(t)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	span := conv.Rounds[0].Results[0].Parts[0]
	pointer := "[mindfs live-compact] folded: archive 123"
	literal := New().Encode(pointer)
	out, err := New().Splice(body, []fold.Replacement{{Span: span, Literal: literal}})
	if err != nil {
		t.Fatalf("splice: %v", err)
	}
	var parsed struct {
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  json.RawMessage `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("spliced body is not valid JSON: %v", err)
	}
	var firstTool, secondTool string
	if err := json.Unmarshal(parsed.Messages[3].Content, &firstTool); err != nil {
		t.Fatalf("first tool content: %v", err)
	}
	if err := json.Unmarshal(parsed.Messages[4].Content, &secondTool); err != nil {
		t.Fatalf("second tool content: %v", err)
	}
	if firstTool != pointer {
		t.Fatalf("tool content = %q, want pointer", firstTool)
	}
	if secondTool != `{"output":"ok"}` {
		t.Fatalf("second tool content changed: %q", secondTool)
	}
	if !bytes.Contains(out, []byte(`\"Path\":\"/tmp/a.txt\"`)) {
		t.Fatal("assistant tool call arguments were rewritten")
	}
}

func TestUsageNormalizesChatCounters(t *testing.T) {
	resp := []byte(`{"usage":{"prompt_tokens":2000,"completion_tokens":3,"total_tokens":2003,"prompt_tokens_details":{"cached_tokens":1500}}}`)
	usage, ok := New().Usage(resp)
	if !ok {
		t.Fatal("usage missing")
	}
	if usage.ContextTokens != 2000 || usage.CacheRead != 1500 || usage.Output != 3 || usage.RewriteTokens != 500 {
		t.Fatalf("usage = %+v", usage)
	}
	if usage.Source != fold.UsageSourceResponse {
		t.Fatalf("source = %q", usage.Source)
	}

	// LLMUX returns prompt_tokens_details:null; the cached prefix is simply zero.
	usage, ok = New().Usage([]byte(`{"usage":{"prompt_tokens":9,"completion_tokens":2,"prompt_tokens_details":null}}`))
	if !ok || usage.CacheRead != 0 || usage.RewriteTokens != 9 || usage.Output != 2 {
		t.Fatalf("null-details usage = %+v, ok=%v", usage, ok)
	}

	if _, ok := New().Usage([]byte(`{"id":"x"}`)); ok {
		t.Fatal("response without usage reported a sample")
	}
}

func TestGuardNeverBlocks(t *testing.T) {
	for _, model := range []string{"gemini-3.1-pro-preview", "claude-opus-5-5", "some-alias"} {
		if v := New().Guard(model, fold.Config{}); v.Block {
			t.Fatalf("%s blocked: %+v", model, v)
		}
	}
	if got := New().Window("gemini-3.1-pro-preview"); got != 0 {
		t.Fatalf("window = %d, want unknown", got)
	}
}
