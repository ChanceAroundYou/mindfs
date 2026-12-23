package responses

import "testing"

func TestScanTracksLastUserMessageOutsideToolOutput(t *testing.T) {
	body := []byte(`{"model":"gpt-6-luna","store":false,"input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"please keep the original output"}]},
		{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"tail app.log"},
		{"type":"custom_tool_call_output","call_id":"c1","output":"show the full output"}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	if conv.LastUserText != "please keep the original output" {
		t.Fatalf("LastUserText = %q", conv.LastUserText)
	}
}

func TestScanTracksPlainUserMessageString(t *testing.T) {
	body := []byte(`{"model":"gpt-6-luna","store":false,"input":[
		{"type":"message","role":"user","content":"do not compact this output"}
	]}`)
	conv, err := New().Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	if conv.LastUserText != "do not compact this output" {
		t.Fatalf("LastUserText = %q", conv.LastUserText)
	}
}
