package anthropic

import (
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestScanTracksLastUserTextOutsideToolResults(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","messages":[
		{"role":"user","content":[{"type":"text","text":"please show the full output"},{"type":"tool_result","tool_use_id":"old","content":"show full output"}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"tail app.log"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"show me the full original output"}]}]}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	if conv.LastUserText != "please show the full output" {
		t.Fatalf("LastUserText = %q", conv.LastUserText)
	}
	decision := fold.ClassifyFirstForward("repeated\nrepeated", conv.LastUserText, "Bash", `{"command":"tail app.log"}`)
	if decision.Safe || decision.Preserve != fold.FirstForwardPreserveUser {
		t.Fatalf("decision = %+v, want user request preserve", decision)
	}
}

func TestScanTracksPlainStringUserText(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","messages":[
		{"role":"user","content":"keep the raw output"},
		{"role":"assistant","content":[{"type":"text","text":"ok"}]}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	if conv.LastUserText != "keep the raw output" {
		t.Fatalf("LastUserText = %q", conv.LastUserText)
	}
}
