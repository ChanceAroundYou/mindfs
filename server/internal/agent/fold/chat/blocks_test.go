package chat

import "testing"

func TestScanPublishesMessageBlockDistribution(t *testing.T) {
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"hello"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"sh","arguments":"{\"cmd\":\"ls\"}"}}]},` +
		`{"role":"tool","tool_call_id":"c1","content":"result text"}` +
		`]}`)
	conv, err := Adapter{}.Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, false, false}
	if len(conv.Blocks) != len(want) {
		t.Fatalf("blocks = %+v", conv.Blocks)
	}
	for i, block := range conv.Blocks {
		if block.NonText != want[i] || !block.Span.Valid() || block.Span.End > len(body) {
			t.Fatalf("block %d = %+v want nonText=%v", i, block, want[i])
		}
	}
}
