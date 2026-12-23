package chat

import "testing"

func TestScanTracksLastUserTextOutsideToolMessages(t *testing.T) {
	body := []byte(`{"model":"gemini-3.1-pro-preview","messages":[
		{"role":"system","content":[{"text":"identity"}]},
		{"role":"user","content":[{"type":"text","text":"keep the full output"}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"exec","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"show me everything"}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	if conv.LastUserText != "keep the full output" {
		t.Fatalf("LastUserText = %q", conv.LastUserText)
	}
}

func TestScanTracksPlainUserMessageText(t *testing.T) {
	body := []byte(`{"model":"gemini-3.1-pro-preview","messages":[
		{"role":"user","content":"retain the raw result"}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	if conv.LastUserText != "retain the raw result" {
		t.Fatalf("LastUserText = %q", conv.LastUserText)
	}
}
