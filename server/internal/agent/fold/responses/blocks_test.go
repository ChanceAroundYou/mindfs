package responses

import "testing"

func TestScanPublishesMessageBlockDistribution(t *testing.T) {
	body := []byte(`{"model":"gpt","input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]},` +
		`{"type":"function_call","call_id":"c1","name":"sh","arguments":"{\"cmd\":\"ls\"}"},` +
		`{"type":"function_call_output","call_id":"c1","output":"result text"},` +
		`{"type":"reasoning","content":[]}` +
		`]}`)
	conv, err := Adapter{}.Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, false, false, true}
	if len(conv.Blocks) != len(want) {
		t.Fatalf("blocks = %+v", conv.Blocks)
	}
	for i, block := range conv.Blocks {
		if block.NonText != want[i] || !block.Span.Valid() || block.Span.End > len(body) {
			t.Fatalf("block %d = %+v want nonText=%v", i, block, want[i])
		}
	}
}
